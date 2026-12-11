package retain

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/Barben360/backsight/internal/attribution"
	"github.com/Barben360/backsight/internal/project"
	"github.com/Barben360/backsight/internal/session"
)

// ProjectKeptOut reports whether project proj is kept out of memory on
// this machine, and why, from its name alone:
//   - an entry of privacy.exclude_paths covers the directory that names it
//     (project.Resolver.NameRoot: what pause --project writes). An entry on
//     a subdirectory, on one linked worktree or on a clone in a throwaway
//     place keeps that directory's sessions out, not the project; or
//   - a checkout of it this PC recorded (RootsOf, the families file) is
//     opted out: under an excluded directory, or by a .backsight.toml. Any
//     existing one is enough, two checkouts sharing a name included; those
//     removed since count only when none is left, by their path (a project
//     moved out of an excluded directory is free).
//
// A project this PC recorded no directory of is not kept out: another
// machine's, or one untouched here for AttributionKeep. A session's record
// that cannot be read is passed over, as if it had not run (one damaged
// file must not refuse every name); when their directory cannot be listed
// at all, every name is refused.
//
// The caller exempts what a name does not decide: the transverse pool, and
// the project of the directory it already checked.
//
// It reads every recorded session: for commands, tool calls and jobs,
// never on a hook's path.
func (a Attributor) ProjectKeptOut(proj, familiesFile string) (bool, string) {
	n := a.nameOut(proj, familiesFile)
	return n.out, n.why
}

// RecordUnreadable begins ProjectKeptOut's reason when every name is
// refused because this PC's record of its projects cannot be read.
const RecordUnreadable = "this PC's record of its projects cannot be read"

// JudgeProject is ProjectKeptOut's answer as why project proj is kept out,
// "" when it is not. doubt: only a directory that may be another project
// of the same name is, or this PC cannot tell: what waits for an answer
// waits, instead of being given up.
func (a Attributor) JudgeProject(proj, familiesFile string) (why string, doubt bool) {
	n := a.nameOut(proj, familiesFile)
	return n.why, n.out && !n.own
}

// nameOut is ProjectKeptOut's answer for a name, and why. own: an entry of
// privacy.exclude_paths is the project's own directory; without it, what is
// kept out may be another project of the same name, or could not be told.
type nameOut struct {
	out, own bool
	why      string
}

func (a Attributor) nameOut(proj, familiesFile string) nameOut {
	a.Resolver = a.Resolver.WithoutAliases() // a directory names its own project
	home := a.Resolver.Home()
	for _, e := range a.Exclude {
		dir := e
		switch {
		case e == "~":
			dir = home
		case strings.HasPrefix(e, "~/"):
			dir = filepath.Join(home, e[2:])
		}
		if a.Resolver.Project(dir) != proj {
			continue
		}
		root := a.Resolver.NameRoot(dir)
		if out, why := a.Resolver.OptedOut(root, a.Exclude); out && !attribution.Throwaway(home, root) {
			return nameOut{true, true, why}
		}
	}
	roots, err := a.RootsOf(proj)
	if err != nil {
		return nameOut{out: true, why: RecordUnreadable + ": " + err.Error()}
	}
	if f, err := LoadFamilies(familiesFile); err == nil && f.Roots[proj] != "" {
		roots = append(roots, f.Roots[proj])
	}
	if there := slices.DeleteFunc(slices.Clone(roots), func(r string) bool { return !isDir(r) }); len(there) > 0 {
		roots = there
	}
	for _, r := range roots {
		if out, why := a.Resolver.OptedOut(r, a.Exclude); out {
			return nameOut{out: true, why: why}
		}
	}
	return nameOut{}
}

// RootsOf lists the directories of project proj this machine's record
// knows, existing or not: the main checkouts its turns worked in
// (Votes.Roots), then those its sessions were launched in or kept out
// from (main.json, which a session kept out of memory leaves too, with no
// turn). Both are kept AttributionKeep after their session's last change.
//
// An existing session directory is proj's when it is named so today, at
// its NameRoot. One removed since is told by its path, when the session was
// filed under proj or the directory itself had the name: its nearest
// directory of proj's name, removed too or still a checkout that gives the
// name. The folder left of a worktree kept in <dir>/proj/<branch> is none; a
// worktree removed from elsewhere, or a name a removed .backsight.toml gave,
// tells nothing. One in a throwaway place (/tmp, ~/.cache) is no checkout of
// proj: a clone there is often excluded while its repository is not.
//
// Every distinct directory is looked at, without git until it may be
// proj's: a session there was filed under proj, or nameHints say so.
func (a Attributor) RootsOf(proj string) ([]string, error) {
	// Windows reports a file there as missing when it is listed.
	if fi, err := os.Stat(a.Dir); err == nil && !fi.IsDir() {
		return nil, &fs.PathError{Op: "read", Path: a.Dir, Err: errors.New("not a directory")}
	}
	turns, err := a.Turns(time.Time{})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, t := range turns {
		// A checkout named otherwise today is no longer proj's (a
		// namesake given a name of its own).
		if r := t.Votes.Roots[proj]; r != "" && !slices.Contains(out, r) && (!isDir(r) || a.Resolver.Project(r) == proj) {
			out = append(out, r)
		}
	}
	known := func(dir string) bool {
		return dir != "" && slices.ContainsFunc(out, func(r string) bool { return inside(dir, r) })
	}
	dirs, err := os.ReadDir(a.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	seen, hints := map[string]bool{}, nameHints{}
	for _, d := range dirs {
		if !d.IsDir() || !session.ValidID(d.Name()) {
			continue
		}
		var st mainLedger
		path, _ := a.mainPaths(d.Name())
		if raw, err := os.ReadFile(path); err != nil || json.Unmarshal(raw, &st) != nil {
			continue
		}
		for _, dir := range []string{st.Launch, st.OptOutDir} {
			if dir == "" || seen[dir] {
				continue
			}
			root := ""
			if isDir(dir) {
				h := hints.of(dir)
				// A subdirectory or a worktree of a root already known adds
				// nothing.
				if st.Project != proj && !slices.Contains(h.names, proj) || known(dir) || known(h.main) {
					continue
				}
				seen[dir] = true
				if a.Resolver.Project(dir) == proj {
					root = a.Resolver.NameRoot(dir)
				}
			} else if st.Project == proj || filepath.Base(dir) == proj {
				seen[dir] = true
				root = a.removedRoot(dir, proj)
			}
			if root != "" && !slices.Contains(out, root) && !attribution.Throwaway(a.Resolver.Home(), root) {
				out = append(out, root)
			}
		}
	}
	return out, nil
}

// hint is what tells, without git, the names a directory may have: names,
// those of the directories above it, of the checkout its linked worktree
// points to (main), and the ones the .backsight.toml files above it set.
type hint struct {
	main  string
	names []string
}

// nameHints gives the hints of directories, each read once.
type nameHints map[string]hint

// of is dir's hint, with those of the directory it resolves to (git names
// a repository by its real path).
func (n nameHints) of(dir string) hint {
	h := n.up(filepath.Clean(dir))
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != filepath.Clean(dir) {
		r := n.up(real)
		h.names = append(slices.Clone(h.names), r.names...)
		if h.main == "" {
			h.main = r.main
		}
	}
	return h
}

func (n nameHints) up(dir string) hint {
	if h, ok := n[dir]; ok {
		return h
	}
	var h hint
	if parent := filepath.Dir(dir); parent != dir {
		h = n.up(parent)
		h.names = append(slices.Clone(h.names), filepath.Base(dir))
	}
	// Whether the resolver trusts the file is its own question.
	if raw, err := os.ReadFile(filepath.Join(dir, ".backsight.toml")); err == nil {
		var s project.Settings
		if toml.Unmarshal(raw, &s) == nil && s.Project != "" {
			h.names = append(h.names, s.Project)
		}
	}
	// A linked worktree's .git is a file: "gitdir: <main>/.git/worktrees/<n>".
	if raw, err := os.ReadFile(filepath.Join(dir, ".git")); err == nil {
		h.main = ""
		if to, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir: "); ok {
			if i := strings.LastIndex(filepath.ToSlash(to), "/.git/worktrees/"); i > 0 {
				if main := filepath.FromSlash(to[:i]); filepath.IsAbs(main) {
					h.main = main
				} else {
					h.main = filepath.Join(dir, main)
				}
				h.names = append(h.names, filepath.Base(h.main))
			}
		}
	}
	n[dir] = h
	return h
}

// removedRoot is the nearest directory named proj from dir, a removed one,
// up, "" when none is or when it is still there and gives its sessions the
// name no more than any folder does.
func (a Attributor) removedRoot(dir, proj string) string {
	for d := filepath.Clean(dir); d != filepath.Dir(d); d = filepath.Dir(d) {
		if filepath.Base(d) != proj {
			continue
		}
		if name, strong := a.Resolver.Named(d); isDir(d) && (!strong || name != proj) {
			return ""
		}
		return d
	}
	return ""
}

func inside(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}
