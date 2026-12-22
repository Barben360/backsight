package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/buildinfo"
	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/feedback"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/redact"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/staleref"
	"github.com/Barben360/backsight/internal/telemetry"
)

// memory states (issue 331, widened by issue 368): the `state` facts that
// say a GitHub pull request or issue is still open, or a change not yet
// released, checked against GitHub. Deterministic (gh, no LLM): run by
// the user, --retire invalidates the ones GitHub contradicts, as forget
// does, reversible with forget --restore; jobs tick runs the same check
// (states_tick.go, decision 0096 §4).

// stateRef is a pull request, issue or release a fact names, as GitHub
// has it.
type stateRef struct {
	Ref     string    `json:"ref"`   // owner/repo#n, or owner/repo@tag for a release
	State   string    `json:"state"` // merged | closed | open | released | published
	At      time.Time `json:"at,omitzero"`
	Release string    `json:"release,omitempty"` // released: the latest release holding the pull request's merge
	URL     string    `json:"url,omitempty"`
}

// stateFact is a fact GitHub contradicts.
type stateFact struct {
	ID      string     `json:"id"`
	Project string     `json:"project,omitempty"`
	Text    string     `json:"text"` // redacted, one line, clipped
	Refs    []stateRef `json:"refs"`
	Command string     `json:"command"`
	// Kind: the kind checked, state, or plan for a plan naming an item
	// (decision 0096 §8); a retirement records it.
	Kind string `json:"kind"`
}

type statesResult struct {
	Read      int         `json:"read"`       // live state and plan facts read
	Checked   int         `json:"checked"`    // of those, a state saying an item is still open, unreleased or not pushed, or a plan naming an item
	Outdated  []stateFact `json:"outdated"`   // GitHub says every item it names is done
	StillOpen int         `json:"still_open"` // GitHub agrees with it on one of its items
	// Review: contradicted too, but the memory also holds another kind
	// (a decision, convention, pitfall…): listed for the user, never
	// retired by the check (decision 0096 §4).
	Review  []stateFact    `json:"review"`
	Skipped map[string]int `json:"skipped"` // why a checked fact was not decided → how many
	Retired []string       `json:"retired,omitempty"`
}

// stateKind and planKind are the kinds the check reads and retires: a
// state saying an item is not done, a plan naming an item (decision 0096
// §8: settled once GitHub says it is done); a retirement records which.
const (
	stateKind = "state"
	planKind  = "plan"
)

// Reasons a checked fact is left undecided.
const (
	skipSaysDone        = "says_done"            // it also says the item was merged, closed or released since
	skipNoRepository    = "no_repository"        // a bare ref, and no project to find its repository by
	skipUnknownName     = "unknown_name"         // a bare ref after a name that is no known project
	skipSeveral         = "several_projects"     // a bare ref, and the text names several projects
	skipOtherProject    = "other_project"        // a bare ref, and the text names a project not the fact's own
	skipClosedUnmerged  = "closed_unmerged"      // a pull request closed without a merge: "not merged" may be true
	skipNewerItem       = "newer_item"           // GitHub's item under that number is newer than the fact: a recreated repository
	skipDoneBefore      = "done_before"          // a plan whose items were all done before it was written: its context, not its pending step
	skipNotFound        = "not_found"            // no such item under the user's owners
	skipAmbiguous       = "several_repositories" // the item exists under several owners
	skipGitHubError     = "github_error"         // GitHub did not answer
	skipNotPushed       = "not_pushed"           // it says a branch or commit is not pushed: no remote tells
	skipNotAPullRequest = "not_a_pull_request"   // an issue said unreleased: no commit to look for in a release
	skipRestored        = "restored"             // the user restored it after a retirement
	skipRestoreUnknown  = "restore_unknown"      // whether the user restored it could not be read
	statesTextMax       = 200
)

var skipWords = map[string]string{
	skipSaysDone:        "also says it was done since",
	skipNoRepository:    "no project to find the repository by",
	skipUnknownName:     "names a repository that is no known project",
	skipSeveral:         "names several projects",
	skipOtherProject:    "names a project other than its own",
	skipClosedUnmerged:  "a pull request closed without a merge",
	skipNewerItem:       "the item under that number is newer than the memory (a recreated repository)",
	skipDoneBefore:      "a plan naming only items done before it was written",
	skipNotFound:        "not found on GitHub under your owners",
	skipAmbiguous:       "found under several owners",
	skipGitHubError:     "GitHub did not answer",
	skipNotPushed:       "says something is not pushed, which GitHub cannot tell",
	skipNotAPullRequest: "says an issue is unreleased, which has no commit to look for",
	skipRestored:        "restored by you after a retirement",
	skipRestoreUnknown:  "whether you restored it could not be read",
}

// ghItem is what GitHub's issues endpoint says of an issue or a pull
// request (the endpoint serves both).
type ghItem struct {
	State       string    `json:"state"` // open | closed
	CreatedAt   time.Time `json:"created_at"`
	ClosedAt    time.Time `json:"closed_at"`
	HTMLURL     string    `json:"html_url"`
	PullRequest *struct {
		MergedAt *time.Time `json:"merged_at"`
	} `json:"pull_request"`
}

var (
	errGHNotFound = errors.New("not found on GitHub")
	errGHAuth     = errors.New("gh is not logged in to GitHub")
)

// ghTimeout bounds one gh call: a stuck one fails that item, not the run.
const ghTimeout = 30 * time.Second

// ghLookPath, ghGet and ghIssue reach GitHub through the gh CLI (its
// login, so private repositories too); variables so tests answer for
// GitHub. ghGet is one `gh api <path>`: a 404 is errGHNotFound, a missing
// login errGHAuth.
var (
	ghLookPath = exec.LookPath
	ghGet      = func(ctx context.Context, path string) ([]byte, error) {
		bin, err := ghLookPath("gh")
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, ghTimeout)
		defer cancel()
		var stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, bin, "api", path)
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			s := stderr.String()
			switch {
			case strings.Contains(s, "HTTP 404"):
				return nil, errGHNotFound
			case strings.Contains(s, "HTTP 401") || strings.Contains(s, "gh auth login"):
				return nil, errGHAuth
			}
			line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
			return nil, fmt.Errorf("gh api: %s", clip(line, 200))
		}
		return out, nil
	}
	ghIssue = ghIssueAPI
)

// ghIssueAPI reads an issue or pull request through ghGet.
func ghIssueAPI(ctx context.Context, owner, repo string, n int) (ghItem, error) {
	out, err := ghGet(ctx, fmt.Sprintf("repos/%s/%s/issues/%d", owner, repo, n))
	if err != nil {
		return ghItem{}, err
	}
	var it ghItem
	if err := json.Unmarshal(out, &it); err != nil || it.State == "" {
		return ghItem{}, fmt.Errorf("gh api: unexpected answer for %s/%s#%d", owner, repo, n)
	}
	return it, nil
}

// ghRelease is what GitHub says of a release.
type ghRelease struct {
	Tag         string    `json:"tag_name"`
	PublishedAt time.Time `json:"published_at"`
	Draft       bool      `json:"draft"`
}

// ghGetJSON reads path into v; an answer that does not parse, or that ok
// finds lacking (a field that must be there), is an error.
func ghGetJSON(ctx context.Context, path string, v any, ok func() bool) error {
	out, err := ghGet(ctx, path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(out, v); err != nil || !ok() {
		return fmt.Errorf("gh api: unexpected answer for %s", path)
	}
	return nil
}

func newMemoryStatesCmd(e *env) *cobra.Command {
	var retire bool
	var proj string
	cmd := &cobra.Command{
		Use:   "states",
		Short: "Check the memories saying a GitHub pull request or issue is still open, or a change unreleased, against GitHub, and list those it contradicts",
		Long: "Lists the delivered-state memories that name a GitHub pull request, issue or release and say it is still open (open, not merged, " +
			"waiting for a review or a decision) or not yet released, checks each item with the gh CLI, and shows those GitHub says were merged, closed " +
			"or released since, with the command that retires each. --retire retires them all; backsight forget --restore <id> undoes one. " +
			"A memory that also holds a decision, convention, pitfall or correction is listed for review, never retired here; one you restored is left out. " +
			"A bare \"PR #12\" is looked up under your own repository owners, in the project the memory names.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if _, err := ghLookPath("gh"); err != nil {
				return &output.Error{Code: output.NeedsUser, Message: "memory states checks GitHub with the gh CLI, which is not installed",
					Actions: []output.Action{{Kind: "install", Cmd: "gh auth login", Why: "install gh (https://cli.github.com), log in, then run backsight memory states again"}}}
			}
			cfg, _, err := loadServerConfig()
			if err != nil {
				return err
			}
			d, _, err := machine()
			if err != nil {
				return err
			}
			var cl *hindsight.Client
			var bank string
			gate := func() error { return nil }
			if retire {
				if err := heldWrites(); err != nil {
					return err
				}
				cl, bank, gate, err = curateWriter()
			} else {
				cl, bank, err = curateClient()
			}
			if err != nil {
				return err
			}
			if proj != "" {
				proj = canonicalProject(cfg, proj)
			}
			ctx := cmd.Context()
			tw := telemetry.New(d.State, telemetry.Common{BinaryVersion: buildinfo.Version})
			facts, projects, owners, err := stateFactsOf(ctx, cl, bank, d, cfg, proj)
			if err != nil {
				return blocked(err)
			}
			res, err := checkStates(ctx, facts, projects, owners, restoreGuard(cl, bank, readerUnhidden(ledgerReader(d, cfg, false, tw))))
			if errors.Is(err, errGHAuth) {
				return &output.Error{Code: output.NeedsUser, Message: "gh is not logged in to GitHub: nothing was checked",
					Actions: []output.Action{{Kind: "relogin", Cmd: "gh auth login", Why: "memory states reads pull requests, issues and releases through gh"}}}
			}
			if err != nil {
				return blocked(err)
			}
			if retire && len(res.Outdated) > 0 {
				if err := gate(); err != nil {
					return err
				}
				for _, f := range res.Outdated {
					if err := cl.Invalidate(ctx, bank, f.ID, retireReason(f, "backsight memory states"), false); err != nil {
						journalRetiredByKind(res)
						return e.report("memory states", res, func() string { return statesText(res, retire) },
							&output.Error{Code: output.Partial, Message: fmt.Sprintf("retired %d of %d, then: %v; run it again to retire the rest", len(res.Retired), len(res.Outdated), err)})
					}
					res.Retired = append(res.Retired, f.ID)
				}
				journalRetiredByKind(res)
			}
			return e.emit("memory states", res, func() string { return statesText(res, retire) })
		},
	}
	cmd.Flags().BoolVar(&retire, "retire", false, "retire every memory listed as outdated (backsight forget --restore <id> undoes one)")
	cmd.Flags().StringVar(&proj, "project", "", `only this project's memories ("transverse" for the transverse pool)`)
	return cmd
}

// stateFactsOf reads what the check needs from the server and this PC:
// the live raw facts tagged kind:state or kind:plan (of project proj, ""
// every one), each once, the bank's projects, and the user's github.com
// owners.
func stateFactsOf(ctx context.Context, cl *hindsight.Client, bank string, d paths.Dirs, cfg config.Config, proj string) (facts []hindsight.Memory, projects, owners []string, err error) {
	tags, err := cl.Tags(ctx, bank, "project:")
	if err != nil {
		return nil, nil, nil, err
	}
	for _, t := range tags {
		projects = append(projects, strings.TrimPrefix(t.Tag, "project:"))
	}
	owners = githubOwners((retain.Attributor{Dir: d.AttributionDir(), Owners: cfg.Projects.OwnOwners, Deny: cfg.Projects.DenyOwners}).OwnOwners())
	seen := map[string]bool{}
	for _, typ := range []string{"world", "experience"} {
		for _, tag := range []string{"kind:" + stateKind, "kind:" + planKind} {
			if err := cl.EachTagged(ctx, bank, typ, "", tag, func(m hindsight.Memory) error {
				if slices.Contains(m.Tags, tag) && !seen[m.ID] && (proj == "" || recall.ProjectOf(m.Tags) == proj) {
					seen[m.ID] = true
					facts = append(facts, m)
				}
				return nil
			}); err != nil {
				return nil, nil, nil, err
			}
		}
	}
	return facts, projects, owners, nil
}

// restoreGuard tells whether the user restored a fact after a retirement
// (decision 0096 §4: a restored memory is never retired again by the
// check, on any PC): this PC's ledger (a restore journals an unhide, which
// stamps unhidden_at), else the server's history of the fact's document,
// where a restore from any PC shows (the pinned server keeps no reason on
// a restored fact). An error when neither can tell: the fact is left
// undecided. unhidden (nil: feedback off, the server alone) tells a
// memory this PC's ledger says was restored.
func restoreGuard(cl *hindsight.Client, bank string, unhidden func(id string) bool) func(context.Context, hindsight.Memory) (bool, error) {
	return func(ctx context.Context, m hindsight.Memory) (bool, error) {
		if unhidden != nil && unhidden(m.ID) {
			return true, nil
		}
		if m.DocumentID == "" {
			return false, errors.New("the memory names no document")
		}
		return cl.FactRestored(ctx, bank, m.DocumentID, m.ID)
	}
}

// readerUnhidden is restoreGuard's local answer from a ledger reader (nil:
// feedback off): an unhide stamped on the memory, which a restore
// journals. A ledger that cannot be read tells nothing.
func readerUnhidden(r feedback.LedgerReader) func(string) bool {
	if r == nil {
		return nil
	}
	return func(id string) bool {
		got, err := r.Get([]string{id})
		return err == nil && !got[id].UnhiddenAt.IsZero()
	}
}

// githubOwners are the github.com owners of owners ("github.com/acme"),
// lower case, each once.
func githubOwners(owners []string) []string {
	var out []string
	for _, o := range owners {
		o = strings.ToLower(o)
		if name, ok := strings.CutPrefix(o, "github.com/"); ok && name != "" && !strings.Contains(name, "/") && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// statesChecker asks GitHub each item, pull request merge, latest release,
// comparison and release once per run.
type statesChecker struct {
	ctx              context.Context
	projects, owners []string
	issues           map[string]ghAnswer
	gets             map[string]getAnswer
}

type getAnswer struct {
	v   any
	err error
}

// cached runs get once per key. An answer got once c's context ended
// (its share of the budget spent) is not kept: the next part of the run,
// on a context of its own, asks again.
func (c *statesChecker) cached(key string, get func() (any, error)) (any, error) {
	if a, ok := c.gets[key]; ok {
		return a.v, a.err
	}
	v, err := get()
	if c.ctx.Err() == nil {
		c.gets[key] = getAnswer{v, err}
	}
	return v, err
}

func (c *statesChecker) lookup(owner, repo string, n int) ghAnswer {
	key := fmt.Sprintf("%s/%s#%d", owner, repo, n)
	if a, ok := c.issues[key]; ok {
		return a
	}
	it, err := ghIssue(c.ctx, owner, repo, n)
	a := ghAnswer{ref: key, owner: owner, repo: repo, n: n, item: it, err: err}
	if c.ctx.Err() == nil { // as cached: an answer cut by the budget is asked again
		c.issues[key] = a
	}
	return a
}

// item finds the one item r names under the repositories it may be in;
// why it cannot, else. errGHAuth stops the run.
func (c *statesChecker) item(r staleref.Ref, m hindsight.Memory, project string) (ghAnswer, string, error) {
	repos, why := refRepos(r, m.Text, project, c.projects, c.owners)
	if why != "" {
		return ghAnswer{}, why, nil
	}
	var found []ghAnswer
	for _, or := range repos {
		a := c.lookup(or[0], or[1], r.Number)
		switch {
		case errors.Is(a.err, errGHAuth):
			return ghAnswer{}, "", errGHAuth
		case errors.Is(a.err, errGHNotFound):
		case a.err != nil:
			return ghAnswer{}, skipGitHubError, nil
		default:
			found = append(found, a)
		}
	}
	switch {
	case len(found) == 0:
		return ghAnswer{}, skipNotFound, nil
	case len(found) > 1:
		return ghAnswer{}, skipAmbiguous, nil
	case newerThan(found[0].item, m):
		return ghAnswer{}, skipNewerItem, nil
	}
	return found[0], "", nil
}

// factVerdict is what GitHub says of a fact: outdated (refs, every item
// done), open (GitHub agrees on one of its items), or skip (why not
// decided).
type factVerdict struct {
	outdated, open bool
	skip           string
	refs           []stateRef
}

func (v *factVerdict) add(s stateRef) {
	if !slices.ContainsFunc(v.refs, func(g stateRef) bool { return g.Ref == s.Ref }) {
		v.refs = append(v.refs, s)
	}
}

// openClaim decides a fact saying a pull request or issue is still open:
// outdated when every item is merged, or closed for an issue.
func (c *statesChecker) openClaim(m hindsight.Memory, refs []staleref.Ref, project string) (factVerdict, error) {
	var v factVerdict
	for _, r := range refs {
		a, why, err := c.item(r, m, project)
		if err != nil || why != "" {
			return factVerdict{skip: why}, err
		}
		v.add(a.stateRef())
	}
	return v.judged(), nil
}

// judged is v decided from its refs: open if one is open, skipped if a
// pull request closed unmerged, else outdated.
func (v factVerdict) judged() factVerdict {
	switch {
	case slices.ContainsFunc(v.refs, func(s stateRef) bool { return s.State == "open" }):
		v.open = true
	case slices.ContainsFunc(v.refs, func(s stateRef) bool { return s.State == closedUnmerged }):
		v.skip = skipClosedUnmerged
	default:
		v.outdated = true
	}
	return v
}

// releaseClaim decides a fact saying a change is not yet released
// (decision 0096 §4): each pull request it names is outdated when its
// merge commit is in the repository's latest release (GitHub's compare of
// the release's tag with the commit answers behind or identical); each
// release tag it names when GitHub finds that release published.
func (c *statesChecker) releaseClaim(m hindsight.Memory, refs []staleref.Ref, tags []staleref.Tag, project string) (factVerdict, error) {
	var v factVerdict
	for _, r := range refs {
		a, why, err := c.item(r, m, project)
		if err != nil || why != "" {
			return factVerdict{skip: why}, err
		}
		s := a.stateRef()
		switch {
		case a.item.PullRequest == nil:
			return factVerdict{skip: skipNotAPullRequest}, nil
		case s.State != "merged":
			v.add(s) // open, or closed unmerged: judged below
			continue
		}
		rel, why, err := c.inLatestRelease(a)
		switch {
		case err != nil || why != "":
			return factVerdict{skip: why}, err
		case rel == nil:
			s.State = "open" // not in a release yet: the memory holds
		default:
			s.State, s.At, s.Release = "released", rel.PublishedAt, rel.Tag
		}
		v.add(s)
	}
	for _, tg := range tags {
		s, why, err := c.published(tg, m, project)
		if err != nil || why != "" {
			return factVerdict{skip: why}, err
		}
		v.add(s)
	}
	return v.judged(), nil
}

// inLatestRelease is the latest release of a's repository when it holds
// a's merge commit, nil when it does not or there is none.
func (c *statesChecker) inLatestRelease(a ghAnswer) (*ghRelease, string, error) {
	base := fmt.Sprintf("repos/%s/%s/", a.owner, a.repo)
	sha, err := c.cached(fmt.Sprintf("%spulls/%d", base, a.n), func() (any, error) {
		var pr struct {
			SHA string `json:"merge_commit_sha"`
		}
		err := ghGetJSON(c.ctx, fmt.Sprintf("%spulls/%d", base, a.n), &pr, func() bool { return pr.SHA != "" })
		return pr.SHA, err
	})
	if why, err := ghFailure(err); why != "" || err != nil {
		return nil, why, err
	}
	latest, err := c.cached(base+"releases/latest", func() (any, error) {
		var rel ghRelease
		err := ghGetJSON(c.ctx, base+"releases/latest", &rel, func() bool { return rel.Tag != "" })
		return rel, err
	})
	if errors.Is(err, errGHNotFound) {
		return nil, "", nil // no release yet
	}
	if why, err := ghFailure(err); why != "" || err != nil {
		return nil, why, err
	}
	rel := latest.(ghRelease)
	path := base + "compare/" + url.PathEscape(rel.Tag) + "..." + sha.(string)
	status, err := c.cached(path, func() (any, error) {
		var cmp struct {
			Status string `json:"status"`
		}
		err := ghGetJSON(c.ctx, path, &cmp, func() bool { return cmp.Status != "" })
		return cmp.Status, err
	})
	if why, err := ghFailure(err); why != "" || err != nil {
		return nil, why, err
	}
	if st := status.(string); st == "behind" || st == "identical" {
		return &rel, "", nil
	}
	return nil, "", nil
}

// published is the release tg names, as GitHub has it: published (not a
// draft) under the one repository it is in, or why it cannot be told.
func (c *statesChecker) published(tg staleref.Tag, m hindsight.Memory, project string) (stateRef, string, error) {
	// The word before a tag is a repository only when it names a known
	// project ("tool v1.10.0"); any other ("Records show v1.10.0") is
	// prose, and the tag is looked up as one with no word before it.
	repos, why := refRepos(staleref.Ref{Qualifier: c.projectWord(tg.Qualifier)}, m.Text, project, c.projects, c.owners)
	if why != "" {
		return stateRef{}, why, nil
	}
	var found []stateRef
	for _, or := range repos {
		path := fmt.Sprintf("repos/%s/%s/releases/tags/%s", or[0], or[1], url.PathEscape(tg.Name))
		v, err := c.cached(path, func() (any, error) {
			var rel ghRelease
			err := ghGetJSON(c.ctx, path, &rel, func() bool { return rel.Tag != "" })
			return rel, err
		})
		if errors.Is(err, errGHNotFound) {
			continue
		}
		if why, err := ghFailure(err); why != "" || err != nil {
			return stateRef{}, why, err
		}
		if rel := v.(ghRelease); !rel.Draft {
			found = append(found, stateRef{Ref: or[0] + "/" + or[1] + "@" + tg.Name, State: "published", At: rel.PublishedAt})
		}
	}
	switch {
	case len(found) == 0:
		return stateRef{}, skipNotFound, nil
	case len(found) > 1:
		return stateRef{}, skipAmbiguous, nil
	}
	return found[0], "", nil
}

// projectWord is q when it names a known project, else "".
func (c *statesChecker) projectWord(q string) string {
	if slices.ContainsFunc(c.projects, func(p string) bool { return strings.EqualFold(p, q) }) {
		return q
	}
	return ""
}

// heldByMention is v unless m is outdated by the items it names while it
// also mentions one GitHub has open ("issues 401 and 402", a bare "#368":
// staleref.Mentions, issue 368): then it is still open, and skipped when
// GitHub cannot tell. A number GitHub does not know is no item. A mention
// only ever keeps a memory, so reading them loosely retires nothing more.
func (c *statesChecker) heldByMention(v factVerdict, m hindsight.Memory, project string) (factVerdict, error) {
	if !v.outdated {
		return v, nil
	}
	for _, r := range staleref.Mentions(m.Text) {
		r.Qualifier = c.projectWord(r.Qualifier)
		a, why, err := c.item(r, m, project)
		switch {
		case err != nil:
			return factVerdict{}, err
		case why == skipNotFound:
		case why != "":
			return factVerdict{skip: why}, nil
		case a.stateRef().State == "open":
			return factVerdict{open: true, refs: []stateRef{a.stateRef()}}, nil
		}
	}
	return v, nil
}

// ghFailure sorts a gh error: errGHAuth stops the run, any other leaves
// the fact undecided.
func ghFailure(err error) (string, error) {
	switch {
	case err == nil:
		return "", nil
	case errors.Is(err, errGHAuth):
		return "", errGHAuth
	case errors.Is(err, errGHNotFound):
		return skipNotFound, nil
	}
	return skipGitHubError, nil
}

// checkStates checks facts against GitHub; errGHAuth stops it. restored
// (nil: not asked) tells a fact the user restored, which is never listed
// again.
//
// Any text naming items can be checked the same way, as a memory with
// that text and its project tag (the briefing's open-item lines, issue
// 390): without kind tags a contradicted one lands in Review. jobs tick's
// verdicts are kept in state.StatesCheck, whose Contradicted lists the
// items GitHub said done, with when.
func checkStates(ctx context.Context, facts []hindsight.Memory, projects, owners []string, restored func(context.Context, hindsight.Memory) (bool, error)) (statesResult, error) {
	return newStatesChecker(ctx, projects, owners).check(facts, restored)
}

// newStatesChecker asks GitHub for one run: each item once, whatever
// asks it (the state memories, then the briefing pages' open items).
func newStatesChecker(ctx context.Context, projects, owners []string) *statesChecker {
	return &statesChecker{ctx: ctx, projects: projects, owners: owners, issues: map[string]ghAnswer{}, gets: map[string]getAnswer{}}
}

// check is checkStates on c's run.
func (c *statesChecker) check(facts []hindsight.Memory, restored func(context.Context, hindsight.Memory) (bool, error)) (statesResult, error) {
	ctx := c.ctx
	res := statesResult{Read: len(facts), Outdated: []stateFact{}, Review: []stateFact{}, Skipped: map[string]int{}}
	for _, m := range facts {
		kinds, _ := recall.KindsOf(m.Tags)
		kind := stateKind
		if slices.Contains(kinds, planKind) && !slices.Contains(kinds, stateKind) {
			kind = planKind
		}
		project := recall.ProjectOf(m.Tags)
		var v factVerdict
		var err error
		if kind == planKind {
			// a plan claims what it names is not done yet, as an open item
			// of a briefing page does, whatever its words
			var checkable bool
			if v, checkable, err = c.openItem(m); err != nil {
				return res, err
			}
			if !checkable {
				continue
			}
			res.Checked++
			if v.outdated && doneBeforeWritten(v.refs, m) {
				v = factVerdict{skip: skipDoneBefore}
			}
		} else {
			refs, tags := staleref.Refs(m.Text), staleref.Tags(m.Text)
			open := len(refs) > 0 && staleref.ClaimsOpen(m.Text)
			unreleased := staleref.ClaimsUnreleased(m.Text)
			pushed := staleref.ClaimsNotPushed(m.Text)
			if !open && !unreleased && !pushed {
				// a state that is also a plan is judged by its state claim
				// alone: with none it is left as written (fails safe)
				continue
			}
			res.Checked++
			switch {
			case pushed:
				v.skip = skipNotPushed
			case unreleased && staleref.SaysReleased(m.Text), !unreleased && staleref.SaysDone(m.Text):
				v.skip = skipSaysDone
			case unreleased:
				v, err = c.releaseClaim(m, refs, tags, project)
			default:
				v, err = c.openClaim(m, refs, project)
			}
			if err == nil {
				v, err = c.heldByMention(v, m, project)
			}
			if err != nil {
				return res, err
			}
		}
		if v.outdated && restored != nil {
			switch was, err := restored(ctx, m); {
			case err != nil:
				v.skip = skipRestoreUnknown
			case was:
				v.skip = skipRestored
			}
		}
		switch {
		case v.skip != "":
			res.Skipped[v.skip]++
		case v.open:
			res.StillOpen++
		default:
			red, _ := redact.Text(m.Text)
			f := stateFact{ID: m.ID, Project: project, Text: clip(strings.Join(strings.Fields(red), " "), statesTextMax),
				Refs: v.refs, Command: "backsight forget " + m.ID, Kind: kind}
			// A fact that is also a decision, convention, pitfall, lesson
			// or correction keeps a durable part a retirement would lose.
			if slices.Equal(kinds, []string{kind}) {
				res.Outdated = append(res.Outdated, f)
			} else {
				res.Review = append(res.Review, f)
			}
		}
	}
	return res, nil
}

// openItem is GitHub's verdict on a line of a briefing page's Open items
// (decision 0096 §6), wrapped as a memory of the page's project written
// when the page was: being listed there is its claim that every pull
// request, issue or release it names is not done yet, whatever its words.
// A version tag counts only when the line speaks of it as a release
// (staleref.ReleaseTags). checkable is false for a line naming none: kept
// as written. A line
// saying something is unreleased is checked as §4 checks such a claim; a
// line saying it was done since, or that something is not pushed, is
// left undecided.
func (c *statesChecker) openItem(m hindsight.Memory) (v factVerdict, checkable bool, err error) {
	// a tag is an item only when the line speaks of it as a release; one
	// cited as context ("a regression since v1.8.0") is not
	refs, tags := staleref.Refs(m.Text), staleref.ReleaseTags(m.Text)
	if len(refs) == 0 && len(tags) == 0 {
		return v, false, nil
	}
	project := recall.ProjectOf(m.Tags)
	unreleased := staleref.ClaimsUnreleased(m.Text)
	switch {
	case staleref.ClaimsNotPushed(m.Text):
		v.skip = skipNotPushed
	case unreleased && staleref.SaysReleased(m.Text), !unreleased && staleref.SaysDone(m.Text):
		v.skip = skipSaysDone
	case unreleased:
		v, err = c.releaseClaim(m, refs, tags, project)
	default:
		for _, r := range refs {
			a, why, err := c.item(r, m, project)
			if err != nil || why != "" {
				return factVerdict{skip: why}, true, err
			}
			v.add(a.stateRef())
		}
		for _, tg := range tags { // a release it names: done once published
			s, why, err := c.published(tg, m, project)
			if err != nil || why != "" {
				return factVerdict{skip: why}, true, err
			}
			v.add(s)
		}
		v = v.judged()
	}
	if err == nil {
		v, err = c.heldByMention(v, m, project)
	}
	return v, true, err
}

// newerThan is whether GitHub's item was created after the fact was
// written (an hour of slack for the clocks): the fact cannot be about it,
// its repository was recreated and the number reused.
func newerThan(it ghItem, m hindsight.Memory) bool {
	when := writtenAt(m)
	return !when.IsZero() && !it.CreatedAt.IsZero() && it.CreatedAt.After(when.Add(time.Hour))
}

// doneBeforeWritten is whether every ref was done before the fact was written: a
// plan cites them as context ("a stale note on PR 15"), and what it plans
// is something else (issue 368). In doubt (a bare date, see writtenAt)
// the plan is kept. Not for a briefing page's open-item line: the page is
// written from older memories, and an item done before it is the stale
// line to drop.
func doneBeforeWritten(refs []stateRef, m hindsight.Memory) bool {
	when := writtenAt(m)
	return !when.IsZero() && !slices.ContainsFunc(refs, func(s stateRef) bool { return s.At.IsZero() || !s.At.Before(when) })
}

// writtenAt is the latest the fact may have been written: its event time,
// or, when that is a bare date (the start of a day, as the server often
// dates a fact), the end of that day, bounded by the server's last write
// of the fact. The pinned server lists no creation time for a fact; an
// item opened the same day as the memory is checked, not skipped
// (decision 0096 §4).
func writtenAt(m hindsight.Memory) time.Time {
	t := m.MentionedAt
	if t.IsZero() {
		return m.UpdatedAt
	}
	if !startOfDay(t) && !startOfDay(t.UTC()) {
		return t
	}
	end := t.Add(24 * time.Hour)
	if u := m.UpdatedAt; !u.IsZero() && u.After(t) && u.Before(end) {
		return u
	}
	return end
}

func startOfDay(t time.Time) bool {
	return t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 && t.Nanosecond() == 0
}

type ghAnswer struct {
	ref         string
	owner, repo string
	n           int
	item        ghItem
	err         error
}

func (a ghAnswer) stateRef() stateRef {
	s := stateRef{Ref: a.ref, State: a.item.State, URL: a.item.HTMLURL}
	if a.item.State == "closed" {
		s.At = a.item.ClosedAt
		switch pr := a.item.PullRequest; {
		case pr != nil && pr.MergedAt != nil:
			s.State, s.At = "merged", *pr.MergedAt
		case pr != nil:
			s.State = closedUnmerged
		}
	}
	return s
}

// closedUnmerged: a pull request closed without a merge, which a "not
// merged" fact may still describe truly; such a fact is skipped.
const closedUnmerged = "closed_unmerged"

// refRepos are the repositories (owner, repo) r may be in, or why it
// cannot be told: a URL's own; else, under every owner, the project named
// just before it, the one project the text names, or the fact's project.
func refRepos(r staleref.Ref, text, project string, projects, owners []string) ([][2]string, string) {
	if !r.Bare() {
		if r.Repo == "." || r.Repo == ".." {
			return nil, skipNotFound
		}
		return [][2]string{{r.Owner, r.Repo}}, ""
	}
	name := ""
	switch named := staleref.Names(text, projects); {
	case r.Qualifier != "" && slices.ContainsFunc(projects, func(p string) bool { return strings.EqualFold(p, r.Qualifier) }):
		name = r.Qualifier
	case r.Qualifier != "":
		return nil, skipUnknownName
	case len(named) > 1:
		return nil, skipSeveral
	case len(named) == 1 && project != "" && !strings.HasPrefix(project, ".") && named[0] != strings.ToLower(project):
		// a project named in passing ("waits for the hindsight release")
		// is no proof the item is in its repository
		return nil, skipOtherProject
	case len(named) == 1:
		name = named[0]
	case project != "" && !strings.HasPrefix(project, "."):
		name = strings.ToLower(project)
	default:
		return nil, skipNoRepository
	}
	if len(owners) == 0 {
		return nil, skipNoRepository
	}
	out := make([][2]string, 0, len(owners))
	for _, o := range owners {
		out = append(out, [2]string{o, name})
	}
	return out, ""
}

// retireReason is the invalidation reason, with GitHub's answer as the
// evidence and who retired it (by).
func retireReason(f stateFact, by string) string {
	var parts []string
	for _, r := range f.Refs {
		parts = append(parts, refEvidence(r, time.RFC3339))
	}
	return "outdated (" + by + "): GitHub says " + strings.Join(parts, ", ")
}

// refEvidence is what GitHub says of r, its time in layout.
func refEvidence(r stateRef, layout string) string {
	state := r.State
	if r.Release != "" {
		state += " in " + r.Release
	}
	return r.Ref + " " + state + " " + r.At.UTC().Format(layout)
}

func statesText(r statesResult, retire bool) string {
	var b strings.Builder
	if len(r.Outdated) > 0 {
		verb := "GitHub says otherwise"
		switch {
		case len(r.Retired) == len(r.Outdated):
			verb = "GitHub says otherwise; retired"
		case len(r.Retired) > 0:
			verb = fmt.Sprintf("GitHub says otherwise; the first %d retired, the others not", len(r.Retired))
		}
		fmt.Fprintf(&b, "%d %s still open or unreleased, and %s:\n", len(r.Outdated), forms(len(r.Outdated), "memory says an item is", "memories say an item is"), verb)
		writeStateFacts(&b, r.Outdated)
	}
	if len(r.Review) > 0 {
		fmt.Fprintf(&b, "%d %s GitHub contradicts but also hold a decision, convention, pitfall or correction: never retired here; read each and forget it if nothing in it holds:\n",
			len(r.Review), forms(len(r.Review), "memory", "memories"))
		writeStateFacts(&b, r.Review)
	}
	fmt.Fprintf(&b, "Read %d %s; %d %s an item is still open, unreleased or not pushed: %d outdated, %d to review, %d still open, %d skipped",
		r.Read, stateMemories(r.Read), r.Checked, forms(r.Checked, "says", "say"), len(r.Outdated), len(r.Review), r.StillOpen, skippedTotal(r))
	if why := skippedWords(r); why != "" {
		b.WriteString(" (" + why + ")")
	}
	b.WriteString(".\n")
	switch {
	case len(r.Retired) > 0:
		fmt.Fprintf(&b, "Retired %d of %d; backsight forget --restore <id> undoes one.\n", len(r.Retired), len(r.Outdated))
	case len(r.Outdated) > 0 && !retire:
		b.WriteString("backsight memory states --retire retires them; backsight forget --restore <id> undoes one.\n")
	}
	return b.String()
}

// stateMemories counts the memories the check reads: states and plans.
func stateMemories(n int) string { return forms(n, "state or plan memory", "state and plan memories") }

func writeStateFacts(b *strings.Builder, facts []stateFact) {
	for _, f := range facts {
		var refs []string
		for _, s := range f.Refs {
			refs = append(refs, refEvidence(s, "2006-01-02"))
		}
		fmt.Fprintf(b, "%s  %s  %s\n  %s\n  %s\n", shortID(f.ID), safeProject(f.Project), strings.Join(refs, ", "), f.Text, f.Command)
	}
	b.WriteString("\n")
}

func skippedTotal(r statesResult) int {
	n := 0
	for _, v := range r.Skipped {
		n += v
	}
	return n
}

func skippedWords(r statesResult) string {
	keys := make([]string, 0, len(r.Skipped))
	for k := range r.Skipped {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%d %s", r.Skipped[k], skipWords[k]))
	}
	return strings.Join(parts, ", ")
}

// forms is one when n is 1, else many.
func forms(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// retiredByKind groups the retired ids of r's outdated facts by the kind
// each was checked as, kinds sorted.
func retiredByKind(r statesResult, retired []string) (kinds []string, ids map[string][]string) {
	kindOf := map[string]string{}
	for _, f := range r.Outdated {
		kindOf[f.ID] = f.Kind
	}
	ids = map[string][]string{}
	for _, id := range retired {
		k := kindOf[id]
		if k == "" {
			k = stateKind
		}
		ids[k] = append(ids[k], id)
	}
	return slices.Sorted(maps.Keys(ids)), ids
}

// journalRetiredByKind journals memory states' retirements, one forget
// per kind, so each record keeps its memory's kind.
func journalRetiredByKind(r statesResult) {
	kinds, ids := retiredByKind(r, r.Retired)
	for _, k := range kinds {
		journalForgetKinds(ids[k], k)
	}
}
