package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/testtool"
)

// workflow is one file of .github/workflows, cut along its YAML indent:
// the top-level env block, then each job and its steps.
type workflow struct {
	name string
	env  string // the top-level env: block, "" without one
	jobs []job
}

type job struct {
	name, raw string
	steps     []string // each block starting at a job's "      - "
}

// blocks cuts s at each match of start, every block running to the next.
func blocks(s string, start *regexp.Regexp) (out []string) {
	idx := start.FindAllStringIndex(s, -1)
	for i, at := range idx {
		end := len(s)
		if i+1 < len(idx) {
			end = idx[i+1][0]
		}
		out = append(out, s[at[0]:end])
	}
	return out
}

func workflows(t *testing.T) []workflow {
	t.Helper()
	files, err := filepath.Glob("../.github/workflows/*.yml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no workflows: %v", err)
	}
	var out []workflow
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		w := workflow{name: filepath.Base(f)}
		for _, s := range blocks(string(raw), regexp.MustCompile(`(?m)^[a-z]`)) {
			switch strings.SplitN(s, ":", 2)[0] {
			case "env":
				w.env = s
			case "jobs":
				for _, j := range blocks(s, regexp.MustCompile(`(?m)^  [a-z0-9_-]+:\s*$`)) {
					w.jobs = append(w.jobs, job{
						name:  strings.TrimSuffix(strings.TrimSpace(strings.SplitN(j, "\n", 2)[0]), ":"),
						raw:   j,
						steps: blocks(j, regexp.MustCompile(`(?m)^      - `)),
					})
				}
			}
		}
		if len(w.jobs) == 0 {
			t.Fatalf("%s: no job found: the checks would prove nothing", w.name)
		}
		out = append(out, w)
	}
	return out
}

// The CI rules of decision 0067's block review, which a workflow edit
// could silently drop.
func TestWorkflowsKeepTheirSafetyRules(t *testing.T) {
	pipe := regexp.MustCompile(`\|\s*tee\b`)
	npm := 0
	for _, w := range workflows(t) {
		for _, j := range w.jobs {
			for _, step := range j.steps {
				name := w.name + " " + j.name + ": " + strings.TrimSpace(strings.SplitN(step, "\n", 2)[0])
				// A pipe into tee hides the test's exit status without pipefail
				// (Actions' default bash has none; shell: bash adds it).
				if pipe.MatchString(step) && !strings.Contains(step, "shell: bash") && !strings.Contains(step, "set -o pipefail") {
					t.Errorf("%s pipes into tee without pipefail", name)
				}
				// A job without its slot fails instead of sharing slot 0.
				if strings.Contains(step, "BACKSIGHT_CI_SLOT:-") {
					t.Errorf("%s defaults BACKSIGHT_CI_SLOT", name)
				}
				// Claude Code's install scripts run with a HOME of their own,
				// not the runner's.
				for _, line := range strings.Split(step, "\n") {
					if strings.Contains(line, "npm install") {
						npm++
						if !regexp.MustCompile(`\bHOME="?\$RUNNER_TEMP/`).MatchString(line) {
							t.Errorf("%s: npm install without an isolated HOME: %s", name, strings.TrimSpace(line))
						}
					}
				}
			}
		}
	}
	if npm == 0 {
		t.Error("no npm install found: the check proves nothing")
	}
}

// The public repository's CI (decision 0068, INDEX rows "0068 runners"
// and "0068 flip timing and runners"): GitHub-hosted runners, the runner
// slot set by the workflow itself, actions pinned to commits.
func TestWorkflowsRunOnHostedRunners(t *testing.T) {
	runsOn := regexp.MustCompile(`(?m)^    runs-on:\s*(.*?)\s*$`)
	slot := regexp.MustCompile(`(?m)^  BACKSIGHT_CI_SLOT: "[1-3]"\s*$`)
	uses := regexp.MustCompile(`(?m)^\s+(?:- )?uses:\s*(.*?)\s*$`)
	pinned := regexp.MustCompile(`^[\w.-]+/[\w./-]+@[0-9a-f]{40} # v\d+\.\d+\.\d+$`)
	run := regexp.MustCompile(`(?m)^      - run:|^        run:`)
	keep := regexp.MustCompile(`(?m)^          persist-credentials: false\s*$`)
	node := regexp.MustCompile(`(?m)^          node-version: "?\d+\.\d+\.\d+"?\s*$`)
	jobs, actions := 0, 0
	for _, w := range workflows(t) {
		runs := false
		for _, j := range w.jobs {
			jobs++
			var on []string
			for _, m := range runsOn.FindAllStringSubmatch(j.raw, -1) {
				on = append(on, m[1])
			}
			// The unit tests and a chain run on Windows (M7 block 2) and
			// macOS too; every other job is Linux's.
			want := "ubuntu-latest"
			if w.name == "ci.yml" {
				switch j.name {
				case "test-windows", "native-chain-windows":
					want = "windows-latest"
				case "test-macos", "macos-chain":
					want = "macos-latest"
				}
			}
			if len(on) != 1 || on[0] != want {
				t.Errorf("%s job %s: runs-on %q, want %s only", w.name, j.name, on, want)
			}
			for _, u := range uses.FindAllStringSubmatch(j.raw, -1) {
				actions++
				if !pinned.MatchString(u[1]) {
					t.Errorf("%s job %s: %q is not pinned to a commit SHA with its version tag", w.name, j.name, u[1])
				}
			}
			for _, step := range j.steps {
				runs = runs || run.MatchString(step)
				// Nothing pushes: the token is not left in .git/config for
				// the steps that follow.
				if strings.Contains(step, "uses: actions/checkout@") && !keep.MatchString(step) {
					t.Errorf("%s job %s: checkout without persist-credentials: false", w.name, j.name)
				}
			}
			// --allow-scripts needs npm 11 or newer (npm 10 rejects it):
			// Node is pinned to an exact version, not the runner's.
			if strings.Contains(j.raw, "npm install") && (!strings.Contains(j.raw, "uses: actions/setup-node@") || !node.MatchString(j.raw)) {
				t.Errorf("%s job %s: npm install without setup-node pinned to an exact Node version", w.name, j.name)
			}
		}
		// A hosted runner has no .env: the workflow sets the slot, once
		// for all its jobs (an unset slot fails on CI, scripts/ports.sh).
		if runs && !slot.MatchString(w.env) {
			t.Errorf("%s runs commands without a workflow-level env BACKSIGHT_CI_SLOT \"1\" to \"3\" (env block: %q)", w.name, w.env)
		}
	}
	if jobs < 7 || actions == 0 {
		t.Errorf("%d jobs and %d actions found, want at least the 7 jobs of ci, gitleaks and release: the checks prove nothing", jobs, actions)
	}
}

// A Docker or native stack job on a hosted runner makes sure of its disk
// right after its checkout, before anything else takes room
// (scripts/ci-free-disk.sh, ci_free_disk_test.go). A restored model cache
// tar is dropped once seeded (it is never saved again).
func TestStackJobsFreeTheDiskFirst(t *testing.T) {
	stack := regexp.MustCompile(`scripts/(sandbox|fresh-install|m6-chain|native-chain|codex/run|vibe/run)\.sh`)
	jobs := 0
	for _, w := range workflows(t) {
		for _, j := range w.jobs {
			if !stack.MatchString(j.raw) {
				continue
			}
			jobs++
			if len(j.steps) < 2 || !strings.Contains(j.steps[0], "uses: actions/checkout@") || !regexp.MustCompile(`(?m)^        run: scripts/ci-free-disk\.sh\s*$`).MatchString(j.steps[1]) {
				t.Errorf("%s job %s: its checkout is not followed by scripts/ci-free-disk.sh", w.name, j.name)
			}
			for _, step := range j.steps {
				if stack.MatchString(step) && strings.Contains(step, "BACKSIGHT_HF_CACHE=") && !strings.Contains(step, "BACKSIGHT_HF_CACHE_DROP=1") {
					t.Errorf("%s job %s: the model cache tar is kept on disk once seeded (BACKSIGHT_HF_CACHE_DROP=1)", w.name, j.name)
				}
			}
		}
	}
	if jobs < 4 {
		t.Errorf("%d stack jobs found, want sandbox, fresh-install, m6-chain and native-chain: the check proves nothing", jobs)
	}
}

// A release is published only once its uploaded draft verifies, and the
// signing key is an environment secret (INDEX row "0068 flip timing and
// runners": published as a draft, verified, then made public).
func TestReleasePublishesAVerifiedDraft(t *testing.T) {
	gr, err := os.ReadFile("../.goreleaser.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^release:\n(?:  .*\n)*  draft: true\n`).Match(gr) {
		t.Error(".goreleaser.yaml does not publish a draft (release.draft: true)")
	}
	steps := []struct{ what, re string }{
		{"owner guard", `for a in "\$GITHUB_ACTOR" "\$GITHUB_TRIGGERING_ACTOR"; do\n +\[ "\$a" = "\$GITHUB_REPOSITORY_OWNER" \] \|\| \{`},
		{"tag guard", `merge-base --is-ancestor "\$GITHUB_SHA" origin/main`},
		{"published guard", `name: Refuse tags already published`},
		{"goreleaser", `uses: goreleaser/goreleaser-action@`},
		{"verify-dist", `make verify-dist`},
		{"draft check", `gh release download "\$GITHUB_REF_NAME"`},
		{"publish", `gh release edit "\$GITHUB_REF_NAME" .*--draft=false`},
	}
	signers := 0
	for _, w := range workflows(t) {
		for _, j := range w.jobs {
			if strings.Contains(j.raw, "secrets.MINISIGN_SECRET_KEY") {
				signers++
				if w.name != "release.yml" || !regexp.MustCompile(`(?m)^    environment: release\s*$`).MatchString(j.raw) {
					t.Errorf("%s job %s reads MINISIGN_SECRET_KEY outside the release environment", w.name, j.name)
				}
			}
			if w.name != "release.yml" {
				continue
			}
			last := 0
			for _, s := range steps {
				at := 0
				for i, step := range j.steps {
					if regexp.MustCompile(s.re).MatchString(step) {
						at = i + 1
					}
				}
				switch {
				case at == 0:
					t.Errorf("release.yml job %s has no %s step", j.name, s.what)
				case at <= last:
					t.Errorf("release.yml job %s: the %s step (%d) comes before the step it must follow (%d)", j.name, s.what, at, last)
				}
				last = max(last, at)
			}
		}
	}
	if signers == 0 {
		t.Error("no job reads MINISIGN_SECRET_KEY: the checks prove nothing")
	}
}

// setupGo is every actions/setup-go step of the workflows, by job.
func setupGo(t *testing.T) (steps []struct{ where, step string }) {
	t.Helper()
	for _, w := range workflows(t) {
		for _, j := range w.jobs {
			for _, s := range j.steps {
				if strings.Contains(s, "uses: actions/setup-go@") {
					steps = append(steps, struct{ where, step string }{w.name + " job " + j.name, s})
				}
			}
		}
	}
	return steps
}

// Every job builds with the patched toolchain go.mod names, never the
// bare go line's .0 release (security review M2: v0.1.0-m5 shipped with
// go1.26.0 and its known stdlib vulnerabilities). setup-go reads only the
// go line of go-version-file, so each step names the version itself.
func TestWorkflowsBuildWithThePinnedToolchain(t *testing.T) {
	mod, err := os.ReadFile("../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^toolchain go(\d+\.\d+\.\d+)\s*$`).FindSubmatch(mod)
	if m == nil {
		t.Fatal("go.mod has no toolchain goX.Y.Z line: builds take the go line's release, unpatched")
	}
	want := regexp.MustCompile(`(?m)^          go-version: "?` + regexp.QuoteMeta(string(m[1])) + `"?(\s+#.*)?$`)
	steps := setupGo(t)
	for _, s := range steps {
		if !want.MatchString(s.step) || strings.Contains(s.step, "go-version-file") {
			t.Errorf("%s: setup-go does not install go.mod's toolchain %s exactly:\n%s", s.where, m[1], s.step)
		}
	}
	if len(steps) < 6 {
		t.Errorf("%d setup-go steps found: the check proves little", len(steps))
	}
}

// A job that signs (goreleaser, the release key) restores no cache: the
// Go build cache is shared with every main-branch job, some of which run
// third-party tools, and GOCACHE objects are trusted on a hit (security
// review M4, the "cacheract" pattern).
func TestSigningJobsRestoreNoCache(t *testing.T) {
	signers := 0
	for _, w := range workflows(t) {
		for _, j := range w.jobs {
			if !strings.Contains(j.raw, "goreleaser/goreleaser-action@") && !strings.Contains(j.raw, "MINISIGN_SECRET_KEY") {
				continue
			}
			signers++
			for _, s := range j.steps {
				if strings.Contains(s, "uses: actions/setup-go@") && !regexp.MustCompile(`(?m)^          cache: false\s*$`).MatchString(s) {
					t.Errorf("%s job %s signs but setup-go restores its cache (cache: false missing)", w.name, j.name)
				}
				if strings.Contains(s, "uses: actions/cache") {
					t.Errorf("%s job %s signs but restores a cache: %s", w.name, j.name, strings.TrimSpace(strings.SplitN(s, "\n", 2)[0]))
				}
			}
		}
	}
	if signers < 2 {
		t.Errorf("%d signing jobs found, want release and snapshot: the check proves nothing", signers)
	}
}

// govulncheck, at a pinned version, fails CI on a vulnerability our code
// reaches, on every change and weekly, as new advisories land on an
// unchanged tree (security review M2).
func TestGovulncheckGuardsTheCode(t *testing.T) {
	run := regexp.MustCompile(`go run golang\.org/x/vuln/cmd/govulncheck@v\d+\.\d+\.\d+ \./\.\.\.`)
	found := 0
	for _, w := range workflows(t) {
		raw, err := os.ReadFile(filepath.Join("../.github/workflows", w.name))
		if err != nil {
			t.Fatal(err)
		}
		for _, j := range w.jobs {
			if !run.MatchString(j.raw) {
				continue
			}
			found++
			for _, on := range []string{`(?m)^  pull_request:`, `(?m)^  push:\n    branches: \[main\]`, `(?m)^  schedule:\n    - cron: "[^"]+"`} {
				if !regexp.MustCompile(on).Match(raw) {
					t.Errorf("%s runs govulncheck but not on %s", w.name, on)
				}
			}
		}
	}
	if found == 0 {
		t.Error("no job runs govulncheck@<version> ./...")
	}
}

// Dependabot keeps the modules and the actions' SHA pins current, weekly,
// one grouped pull request per ecosystem (security review M2).
func TestDependabotTracksModulesAndActionsNotTheNativeLock(t *testing.T) {
	raw, err := os.ReadFile("../.github/dependabot.yml")
	if err != nil {
		t.Fatal(err)
	}
	updates := blocks(string(raw), regexp.MustCompile(`(?m)^  - package-ecosystem:`))
	seen := map[string]bool{}
	for _, u := range updates {
		eco := strings.Trim(strings.TrimSpace(strings.SplitN(strings.SplitN(u, ":", 2)[1], "\n", 2)[0]), `"'`)
		seen[eco] = true
		wants := []string{`(?m)^      interval: "?weekly"?\s*$`, `(?m)^    groups:\s*$`, `(?m)^    directory: "?/"?\s*$`}
		if eco == "pip" {
			// The native lock must match the pinned image (0078), overrides.txt
			// aside: every package in it is ignored, security updates included.
			wants = []string{`(?m)^    directory: "?/internal/server/nativelock"?\s*$`, `(?m)^      - dependency-name: "\*"\s*$`}
		}
		for _, want := range wants {
			if !regexp.MustCompile(want).MatchString(u) {
				t.Errorf("dependabot %s: no %s", eco, want)
			}
		}
	}
	for _, eco := range []string{"gomod", "github-actions", "pip"} {
		if !seen[eco] {
			t.Errorf("dependabot.yml does not track %s (found %v)", eco, seen)
		}
	}
}

// releaseNotesStep is the release job's step that refuses a tag without
// its hand-written notes, and the goreleaser step that publishes them.
func releaseNotesStep(t *testing.T) (check, goreleaser string, order []int) {
	t.Helper()
	for _, w := range workflows(t) {
		if w.name != "release.yml" {
			continue
		}
		for _, j := range w.jobs {
			for i, step := range j.steps {
				switch {
				case strings.Contains(step, `notes="docs/releases/$GITHUB_REF_NAME.md"`):
					check = step
					order = append(order, i)
				case strings.Contains(step, "uses: goreleaser/goreleaser-action@"):
					goreleaser = step
					order = append(order, i)
				}
			}
		}
	}
	if check == "" || goreleaser == "" {
		t.Fatalf("release.yml: notes step found %v, goreleaser step found %v", check != "", goreleaser != "")
	}
	return check, goreleaser, order
}

// A release publishes its hand-written notes (docs/releases/<tag>.md), not
// goreleaser's list of commit subjects, and a tag without them, or without
// its row in docs/compatibility.md, stops before anything is built.
func TestReleasePublishesHandWrittenNotes(t *testing.T) {
	testtool.SkipWindows(t, "linux-only: POSIX script")
	check, goreleaser, order := releaseNotesStep(t)
	if len(order) != 2 || order[0] > order[1] {
		t.Errorf("release.yml: the notes check must come before goreleaser (steps %v)", order)
	}
	if !regexp.MustCompile(`(?m)^\s+args: release --clean --release-notes docs/releases/\$\{\{ github\.ref_name \}\}\.md\s*$`).MatchString(goreleaser) {
		t.Errorf("release.yml: goreleaser does not publish docs/releases/<tag>.md:\n%s", goreleaser)
	}
	gr, err := os.ReadFile("../.goreleaser.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// changelog.disable would skip --release-notes too (goreleaser 2.14).
	if regexp.MustCompile(`(?m)^changelog:\n(?:  .*\n)*  disable:`).Match(gr) {
		t.Error(".goreleaser.yaml disables the changelog: that drops --release-notes, and the release would have no notes")
	}

	_, body, ok := strings.Cut(check, "run: |\n")
	if !ok {
		t.Fatalf("the notes step has no run block:\n%s", check)
	}
	script := regexp.MustCompile(`(?m)^ {10}`).ReplaceAllString(body, "")
	const row = "| Release | x |\n|---|---|\n| v9.8.7 | 1.1.0 |\n"
	cases := []struct {
		name, notes, compat string
		ok                  bool
		says                string
	}{
		{"notes and row", "What it is.\n", row, true, ""},
		{"no notes", "", row, false, "docs/releases/v9.8.7.md is missing or empty"},
		{"empty notes", "-", row, false, "docs/releases/v9.8.7.md is missing or empty"},
		{"no row", "What it is.\n", "| v9.8.70 | 1.1.0 |\n", false, "docs/compatibility.md has no row for v9.8.7"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "docs", "releases"), 0o755); err != nil {
				t.Fatal(err)
			}
			switch c.notes {
			case "":
			case "-":
				_ = os.WriteFile(filepath.Join(dir, "docs", "releases", "v9.8.7.md"), nil, 0o644)
			default:
				_ = os.WriteFile(filepath.Join(dir, "docs", "releases", "v9.8.7.md"), []byte(c.notes), 0o644)
			}
			_ = os.WriteFile(filepath.Join(dir, "docs", "compatibility.md"), []byte(c.compat), 0o644)
			cmd := exec.Command("bash", "-eo", "pipefail", "-c", script)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GITHUB_REF_NAME=v9.8.7")
			out, err := cmd.CombinedOutput()
			if (err == nil) != c.ok || !strings.Contains(string(out), c.says) {
				t.Errorf("ok %v, want %v; output %q, want it to say %q", err == nil, c.ok, out, c.says)
			}
		})
	}
}

// A tag pushed twice must not race two releases (v0.1.5-m5: the second
// run replaced the first's draft under its uploads), nor touch a release
// already published.
func TestReleaseRunsOnceATag(t *testing.T) {
	testtool.SkipWindows(t, "linux-only: POSIX script")
	raw, err := os.ReadFile("../.github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^concurrency:\n  group: release-\$\{\{ github\.ref \}\}\n  cancel-in-progress: true\n`).Match(raw) {
		t.Error("release.yml: no workflow-level concurrency group on the tag cancelling the older run")
	}
	var guard string
	for _, w := range workflows(t) {
		for _, j := range w.jobs {
			for _, s := range j.steps {
				if w.name == "release.yml" && strings.Contains(s, "name: Refuse tags already published") {
					guard = s
				}
			}
		}
	}
	_, body, ok := strings.Cut(guard, "run: |\n")
	if !ok {
		t.Fatalf("release.yml: no published-tag guard with a run block:\n%s", guard)
	}
	script := regexp.MustCompile(`(?m)^ {10}`).ReplaceAllString(body, "")
	cases := []struct {
		name, gh string // the fake gh's body
		ok       bool
		says     string
	}{
		{"no release yet", "echo 'release not found' >&2; exit 1", true, ""},
		{"draft of an earlier run", "echo true", true, ""},
		{"published", "echo false", false, "v9.8.7 is already published"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\n"+c.gh+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "-eo", "pipefail", "-c", script)
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "GITHUB_REF_NAME=v9.8.7", "GITHUB_REPOSITORY=o/r")
			out, err := cmd.CombinedOutput()
			if (err == nil) != c.ok || !strings.Contains(string(out), c.says) {
				t.Errorf("ok %v, want %v; output %q, want it to say %q", err == nil, c.ok, out, c.says)
			}
		})
	}
}

// A stalled step ends its job instead of holding a runner for hours (an apt
// mirror once kept the test job waiting 2 h): every job has a time limit,
// and minisign comes from its pinned, checksummed release, never from apt.
func TestWorkflowsBoundEveryJob(t *testing.T) {
	limit := regexp.MustCompile(`(?m)^    timeout-minutes: \d+\s*$`)
	jobs, minisign := 0, 0
	for _, w := range workflows(t) {
		for _, j := range w.jobs {
			jobs++
			if !limit.MatchString(j.raw) {
				t.Errorf("%s job %s: no job-level timeout-minutes", w.name, j.name)
			}
			if strings.Contains(j.raw, "apt-get") && strings.Contains(j.raw, "minisign") {
				t.Errorf("%s job %s: installs minisign through apt", w.name, j.name)
			}
			minisign += strings.Count(j.raw, "scripts/ci-minisign.sh")
		}
	}
	if jobs < 7 || minisign < 4 {
		t.Errorf("%d jobs and %d ci-minisign.sh steps found, want the 7 jobs and the 4 minisign installs: the check proves nothing", jobs, minisign)
	}
}

// ci.yml runs the whole unit-test suite on Windows (M7 block 2): the job
// exists and runs `go test ./...` uncached, one slice per matrix entry
// (TestCISlicesRunEverySlice), every test of the slice (none skipped by
// name), with the files of the tests on a year of generated history on
// the runner's local disk (Task 12b).
func TestCIRunsTheUnitTestsOnWindows(t *testing.T) {
	for _, w := range workflows(t) {
		if w.name != "ci.yml" {
			continue
		}
		for _, j := range w.jobs {
			if j.name != "test-windows" {
				continue
			}
			if !strings.Contains(j.raw, "runs-on: windows-latest") || !strings.Contains(j.raw, "go test ./... -count=1") {
				t.Errorf("ci.yml job test-windows does not run go test ./... -count=1 on windows-latest:\n%s", j.raw)
			}
			// a slice runs its tests only; the pattern comes from the
			// slicer, the step stopping when it fails (an empty -run would
			// run everything, unseen)
			if !strings.Contains(j.raw, `$pattern = go run ./scripts/testshard `) || !strings.Contains(j.raw, `if ($LASTEXITCODE -ne 0 -or -not $pattern) { exit 1 }`) || !strings.Contains(j.raw, `-run "$pattern"`) {
				t.Errorf("ci.yml job test-windows does not run the slice testshard prints, stopping when it fails:\n%s", j.raw)
			}
			// a slow package: go test's default bound per package would
			// cut it.
			if m := regexp.MustCompile(`go test \./\.\.\. -count=1 -timeout (\d+)m\b`).FindStringSubmatch(j.raw); m == nil || atoi(m[1]) < 15 {
				t.Errorf("ci.yml job test-windows does not give go test a timeout of 15 minutes or more (-timeout <n>m):\n%s", j.raw)
			}
			if strings.Contains(j.raw, "-skip") {
				t.Errorf("ci.yml job test-windows skips tests by name (-skip): every test of the slice runs:\n%s", j.raw)
			}
			if !strings.Contains(j.raw, "BACKSIGHT_TEST_BENCH_DIR: ${{ runner.temp }}") {
				t.Errorf("ci.yml job test-windows does not put the generated histories' files on the runner's local disk (BACKSIGHT_TEST_BENCH_DIR: ${{ runner.temp }}):\n%s", j.raw)
			}
			return
		}
	}
	t.Error("ci.yml has no test-windows job")
}

// ci.yml runs the whole unit-test suite on macOS, one slice per matrix
// entry (TestCISlicesRunEverySlice), none skipped by name, and the macOS
// chain on a real Mac: compiling for darwin/arm64 proves neither.
func TestCIRunsTheTestsAndAChainOnMacOS(t *testing.T) {
	jobs := ciJobs(t)
	j, ok := jobs["test-macos"]
	if !ok {
		t.Fatal("ci.yml has no test-macos job")
	}
	for _, want := range []string{
		"pattern=$(go run ./scripts/testshard ",
		`[ -n "$pattern" ] || exit 1`, // an empty -run would run everything, unseen
		`-run "$pattern"`,
	} {
		if !strings.Contains(j.raw, want) {
			t.Errorf("ci.yml job test-macos does not run the slice testshard prints, stopping when it fails (no %q):\n%s", want, j.raw)
		}
	}
	if m := regexp.MustCompile(`go test \./\.\.\. -count=1 -timeout (\d+)m\b`).FindStringSubmatch(j.raw); m == nil || atoi(m[1]) < 15 {
		t.Errorf("ci.yml job test-macos does not run go test ./... -count=1 with a timeout of 15 minutes or more:\n%s", j.raw)
	}
	if strings.Contains(j.raw, "-skip") {
		t.Errorf("ci.yml job test-macos skips tests by name (-skip):\n%s", j.raw)
	}
	if c := jobs["macos-chain"]; !regexp.MustCompile(`(?m)^      - run: .*\bscripts/macos-chain\.sh\s*$`).MatchString(c.raw) {
		t.Errorf("ci.yml has no macos-chain job running scripts/macos-chain.sh:\n%s", c.raw)
	}
}

// ciJobs is ci.yml's jobs by name.
func ciJobs(t *testing.T) map[string]job {
	t.Helper()
	for _, w := range workflows(t) {
		if w.name == "ci.yml" {
			out := map[string]job{}
			for _, j := range w.jobs {
				out[j.name] = j
			}
			return out
		}
	}
	t.Fatal("no ci.yml")
	return nil
}

// A job running the tests in slices (scripts/testshard) runs every one of
// them: its matrix lists 0 to total-1, the total it gives the slicer, and
// one failing slice does not cancel the others' results.
func TestCISlicesRunEverySlice(t *testing.T) {
	total := regexp.MustCompile(`(?:SHARDS=|-total )(\d+)\b`)
	matrix := regexp.MustCompile(`(?m)^        shard: \[([0-9, ]*)\]\s*$`)
	sliced := 0
	for name, j := range ciJobs(t) {
		if !strings.Contains(j.raw, "scripts/testshard") && !strings.Contains(j.raw, "make test-shard") {
			continue
		}
		sliced++
		totals := total.FindAllStringSubmatch(j.raw, -1)
		m := matrix.FindStringSubmatch(j.raw)
		if len(totals) != 1 || m == nil {
			t.Errorf("job %s: want one slice total and one shard matrix, found totals %v and matrix %v", name, totals, m)
			continue
		}
		n := atoi(totals[0][1])
		var want []string
		for i := range n {
			want = append(want, strconv.Itoa(i))
		}
		if got := strings.ReplaceAll(m[1], " ", ""); got != strings.Join(want, ",") || n < 2 {
			t.Errorf("job %s: matrix shard [%s] for %d slices, want [%s]", name, m[1], n, strings.Join(want, ", "))
		}
		if !strings.Contains(j.raw, "fail-fast: false") {
			t.Errorf("job %s: a failing slice cancels the others (fail-fast: false missing)", name)
		}
	}
	if sliced < 3 {
		t.Errorf("%d sliced jobs found, want test-race, test-windows and test-macos: the check proves nothing", sliced)
	}
}

// The required check "test" stands for every Linux test job, and for the
// changes job, whose failure would skip the chains while their checks
// pass as skipped: it runs whatever they ended with and fails unless all
// passed.
func TestCITestCheckNeedsEveryLinuxTestJob(t *testing.T) {
	jobs := ciJobs(t)
	test, ok := jobs["test"]
	if !ok {
		t.Fatal("ci.yml has no test job (a required check)")
	}
	m := regexp.MustCompile(`(?m)^    needs: \[([^\]]*)\]\s*$`).FindStringSubmatch(test.raw)
	if m == nil {
		t.Fatalf("ci.yml job test has no needs: [...] list:\n%s", test.raw)
	}
	needs := map[string]bool{}
	for _, n := range strings.Split(m[1], ",") {
		needs[strings.TrimSpace(n)] = true
	}
	runsTests := regexp.MustCompile(`make (test-shard|test-hooks|test-sweep|cross)\b|ci-docs-only\.sh`)
	found := 0
	for name, j := range jobs {
		if name == "test" || !runsTests.MatchString(j.raw) {
			continue
		}
		found++
		if !needs[name] {
			t.Errorf("ci.yml job %s runs Linux tests or checks, but the required test job does not need it", name)
		}
	}
	if found < 5 {
		t.Errorf("%d jobs found for the test check, want changes, test-race, test-hooks, test-sweep and checks: the check proves nothing", found)
	}
	if !regexp.MustCompile(`(?m)^    if: always\(\)\s*$`).MatchString(test.raw) || !strings.Contains(test.raw, `all(.[]; .result == "success")`) {
		t.Errorf("ci.yml job test does not run always and fail unless every job it needs succeeded:\n%s", test.raw)
	}
}

// Windows runs its Go tests in PowerShell: Git Bash's runtime enables the
// backup privilege, go.exe inherits it, and Go opens files for reading
// with backup semantics, so a read passes a deny ACE and the tests of an
// unreadable file fail (TestCreditFallsBackToTheSessionStateWhenTheJournalIsUnreadable).
func TestCIRunsWindowsTestsInPowerShell(t *testing.T) {
	steps := 0
	for name, j := range ciJobs(t) {
		if !strings.Contains(j.raw, "runs-on: windows-latest") {
			continue
		}
		for _, step := range j.steps {
			if !regexp.MustCompile(`(?m)^\s+(?:run: )?go test `).MatchString(step) {
				continue
			}
			steps++
			if !regexp.MustCompile(`(?m)^        shell: pwsh\s*$`).MatchString(step) {
				t.Errorf("ci.yml job %s runs go test outside PowerShell:\n%s", name, step)
			}
		}
	}
	if steps == 0 {
		t.Error("no go test step found on Windows: the check proves nothing")
	}
}

// No test may fail because of wall-clock time (CONTRIBUTING.md, Tests): no
// workflow runs time budgets (a list of them, a job or a make target of
// their own), the Makefile has no such target, and make test's second
// line, the tests on a year of generated history, runs on Linux in a job
// the required check needs (TestCITestCheckNeedsEveryLinuxTestJob).
func TestCIHoldsNoTestToATime(t *testing.T) {
	budget := regexp.MustCompile(`TIME_BUDGETS|bench-index|Test\w*Budgets?\b`)
	sweeps := 0
	for _, w := range workflows(t) {
		if m := budget.FindString(w.env); m != "" {
			t.Errorf("%s: its env names time budgets (%q)", w.name, m)
		}
		for _, j := range w.jobs {
			if j.name == "bench" || strings.Contains(j.name, "budget") {
				t.Errorf("%s: job %s is a time budgets' job", w.name, j.name)
			}
			for _, step := range j.steps {
				if m := budget.FindString(step); m != "" {
					t.Errorf("%s job %s: a step runs time budgets (%q):\n%s", w.name, j.name, m, step)
				}
				if w.name == "ci.yml" && strings.Contains(step, "make test-sweep") {
					sweeps++
					if !strings.Contains(j.raw, "runs-on: ubuntu-latest") {
						t.Errorf("ci.yml job %s runs make test-sweep off Linux", j.name)
					}
				}
			}
		}
	}
	if sweeps != 1 {
		t.Errorf("ci.yml runs make test-sweep %d times, want once", sweeps)
	}
	mk, err := os.ReadFile("../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	if m := regexp.MustCompile(`(?m)^[a-z-]*(bench|budget)[a-z-]*:`).Find(mk); m != nil {
		t.Errorf("the Makefile has a time budgets' target: %q", m)
	}
	if !regexp.MustCompile(`(?m)^test-sweep:\n\tgo test `).Match(mk) || !regexp.MustCompile(`(?m)^test:\n(?:\t.*\n)*\t@\$\(MAKE\) --no-print-directory test-sweep$`).Match(mk) {
		t.Error("the Makefile has no test-sweep target that make test runs")
	}
}

// docsOnlyGate is the one if: a chain job may have: it skips a pull
// request that changes documentation alone (ci.yml changes).
var docsOnlyGate = regexp.MustCompile(`(?m)^    if: needs\.changes\.outputs\.code == 'true'\s*$`)

// withoutDocsOnlyGate is a job's header without its docs-only gate: any
// if: left is one that may skip the job on a code change.
func withoutDocsOnlyGate(header string) string {
	return docsOnlyGate.ReplaceAllString(header, "")
}

// A docs-only pull request skips the jobs the docs cannot reach, and only
// those: the sandbox tests and fresh-install search the embedded docs
// (guide search), the required checks must run.
func TestCIDocsOnlySkipsOnlyWhatDocsCannotReach(t *testing.T) {
	want := map[string]bool{"test-windows": true, "m6-chain": true, "codex-chain": true, "vibe-chain": true, "native-chain": true, "native-chain-windows": true,
		"test-macos": true, "macos-chain": true}
	for name, j := range ciJobs(t) {
		gated := docsOnlyGate.MatchString(j.raw)
		if gated != want[name] {
			t.Errorf("ci.yml job %s: skipped for docs alone = %v, want %v", name, gated, want[name])
		}
		if gated && !regexp.MustCompile(`(?m)^    needs: changes\s*$`).MatchString(j.raw) {
			t.Errorf("ci.yml job %s reads the changes job's output without needing it", name)
		}
	}
}

// atoi is s as a number, 0 when it is not one.
func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
