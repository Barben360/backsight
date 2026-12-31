package harness

import (
	"strings"
	"testing"
)

// fakeGitBashProbe describes a Windows machine for VibeGitBash: env (read
// case-insensitively, as Windows does) and the files that exist (paths
// compared case-insensitively, as Windows does).
func fakeGitBashProbe(env map[string]string, files ...string) VibeGitBashProbe {
	exists := map[string]bool{}
	for _, f := range files {
		exists[strings.ToLower(f)] = true
	}
	return VibeGitBashProbe{
		Getenv: func(k string) string {
			for key, v := range env {
				if strings.EqualFold(key, k) {
					return v
				}
			}
			return ""
		},
		Exists: func(p string) bool { return exists[strings.ToLower(p)] },
	}
}

// VibeGitBash finds bash.exe in an absolute PATH entry, the first one
// wins; relative and quoted entries are handled as Vibe's _path_matches
// handles them.
func TestVibeGitBashOnPath(t *testing.T) {
	p := fakeGitBashProbe(
		map[string]string{"PATH": `C:\Tools;C:\Git\bin`},
		`C:\Git\bin\bash.exe`,
	)
	if got := VibeGitBash(p); got != `C:\Git\bin\bash.exe` {
		t.Errorf("got %q", got)
	}
	// The first PATH entry holding bash.exe wins.
	p = fakeGitBashProbe(
		map[string]string{"PATH": `C:\A\bin;C:\B\bin`},
		`C:\A\bin\bash.exe`, `C:\B\bin\bash.exe`,
	)
	if got := VibeGitBash(p); got != `C:\A\bin\bash.exe` {
		t.Errorf("first match: got %q", got)
	}
	// Relative entries are not searched, quoted ones are unquoted.
	p = fakeGitBashProbe(
		map[string]string{"PATH": `relative\dir;"C:\Quoted Dir"`},
		`C:\Quoted Dir\bash.exe`,
	)
	if got := VibeGitBash(p); got != `C:\Quoted Dir\bash.exe` {
		t.Errorf("quoted entry: got %q", got)
	}
	// The environment is read case-insensitively, as Windows reads it.
	p = fakeGitBashProbe(
		map[string]string{"Path": `C:\Git\bin`},
		`C:\Git\bin\bash.exe`,
	)
	if got := VibeGitBash(p); got != `C:\Git\bin\bash.exe` {
		t.Errorf("case-insensitive env: got %q", got)
	}
}

// The WSL launcher (System32) and the WindowsApps stub are skipped, so a
// real Git Bash listed after them still wins — Vibe's own comment: "the
// WSL launcher often comes first, and a Git Bash after it must win".
func TestVibeGitBashSkipsStubs(t *testing.T) {
	p := fakeGitBashProbe(
		map[string]string{"PATH": `C:\Windows\System32;C:\Users\bstest\AppData\Local\PortableGit\bin`},
		`C:\Windows\System32\bash.exe`,
		`C:\Users\bstest\AppData\Local\PortableGit\bin\bash.exe`,
	)
	want := `C:\Users\bstest\AppData\Local\PortableGit\bin\bash.exe`
	if got := VibeGitBash(p); got != want {
		t.Errorf("WSL launcher first: got %q, want %q", got, want)
	}
	p = fakeGitBashProbe(
		map[string]string{"PATH": `C:\Users\bstest\AppData\Local\Microsoft\WindowsApps;C:\Git\bin`},
		`C:\Users\bstest\AppData\Local\Microsoft\WindowsApps\bash.exe`,
		`C:\Git\bin\bash.exe`,
	)
	if got := VibeGitBash(p); got != `C:\Git\bin\bash.exe` {
		t.Errorf("WindowsApps stub first: got %q", got)
	}
	// Only stubs: not found on PATH, and nothing else either.
	p = fakeGitBashProbe(
		map[string]string{"PATH": `C:\Windows\System32`},
		`C:\Windows\System32\bash.exe`,
	)
	if got := VibeGitBash(p); got != "" {
		t.Errorf("only the WSL launcher: got %q", got)
	}
}

// No bash.exe on PATH: the bash beside the git.exe PATH finds, at the git
// root's bin then usr/bin — the PortableGit layout of the test VM (git.exe
// in cmd\, bash.exe in bin\).
func TestVibeGitBashBesideGit(t *testing.T) {
	git := `C:\Users\bstest\AppData\Local\PortableGit\cmd\git.exe`
	p := fakeGitBashProbe(
		map[string]string{"PATH": `C:\Users\bstest\AppData\Local\PortableGit\cmd`},
		git, `C:\Users\bstest\AppData\Local\PortableGit\bin\bash.exe`,
	)
	want := `C:\Users\bstest\AppData\Local\PortableGit\bin\bash.exe`
	if got := VibeGitBash(p); got != want {
		t.Errorf("PortableGit: got %q, want %q", got, want)
	}
	// usr\bin is tried when bin has no bash.exe.
	p = fakeGitBashProbe(
		map[string]string{"PATH": `C:\Git\cmd`},
		`C:\Git\cmd\git.exe`, `C:\Git\usr\bin\bash.exe`,
	)
	if got := VibeGitBash(p); got != `C:\Git\usr\bin\bash.exe` {
		t.Errorf("usr/bin: got %q", got)
	}
	// bin wins over usr\bin when both exist.
	p = fakeGitBashProbe(
		map[string]string{"PATH": `C:\Git\cmd`},
		`C:\Git\cmd\git.exe`, `C:\Git\bin\bash.exe`, `C:\Git\usr\bin\bash.exe`,
	)
	if got := VibeGitBash(p); got != `C:\Git\bin\bash.exe` {
		t.Errorf("bin before usr/bin: got %q", got)
	}
	// A git with no bash beside it finds nothing.
	p = fakeGitBashProbe(
		map[string]string{"PATH": `C:\Git\cmd`},
		`C:\Git\cmd\git.exe`,
	)
	if got := VibeGitBash(p); got != "" {
		t.Errorf("git without bash: got %q", got)
	}
}

// The standard Git for Windows install folders, under ProgramFiles,
// ProgramFiles(x86) and LOCALAPPDATA, each with Git\bin and
// Programs\Git\bin.
func TestVibeGitBashStandardDirs(t *testing.T) {
	p := fakeGitBashProbe(
		map[string]string{"ProgramFiles": `C:\Program Files`},
		`C:\Program Files\Git\bin\bash.exe`,
	)
	if got := VibeGitBash(p); got != `C:\Program Files\Git\bin\bash.exe` {
		t.Errorf("ProgramFiles: got %q", got)
	}
	p = fakeGitBashProbe(
		map[string]string{"ProgramFiles(x86)": `C:\Program Files (x86)`},
		`C:\Program Files (x86)\Git\bin\bash.exe`,
	)
	if got := VibeGitBash(p); got != `C:\Program Files (x86)\Git\bin\bash.exe` {
		t.Errorf("ProgramFiles(x86): got %q", got)
	}
	p = fakeGitBashProbe(
		map[string]string{"LOCALAPPDATA": `C:\Users\bstest\AppData\Local`},
		`C:\Users\bstest\AppData\Local\Programs\Git\bin\bash.exe`,
	)
	want := `C:\Users\bstest\AppData\Local\Programs\Git\bin\bash.exe`
	if got := VibeGitBash(p); got != want {
		t.Errorf("LOCALAPPDATA Programs: got %q, want %q", got, want)
	}
	// PATH and git-adjacent win over the standard folders.
	p = fakeGitBashProbe(
		map[string]string{
			"PATH":         `C:\Git\bin`,
			"ProgramFiles": `C:\Program Files`,
		},
		`C:\Git\bin\bash.exe`, `C:\Program Files\Git\bin\bash.exe`,
	)
	if got := VibeGitBash(p); got != `C:\Git\bin\bash.exe` {
		t.Errorf("PATH before standard dirs: got %q", got)
	}
}

// Nothing anywhere: "".
func TestVibeGitBashNone(t *testing.T) {
	if got := VibeGitBash(fakeGitBashProbe(map[string]string{})); got != "" {
		t.Errorf("empty machine: got %q", got)
	}
	if got := VibeGitBash(fakeGitBashProbe(map[string]string{"PATH": `C:\Windows\System32`})); got != "" {
		t.Errorf("no bash anywhere: got %q", got)
	}
}
