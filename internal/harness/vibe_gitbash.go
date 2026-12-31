package harness

import "strings"

// Git Bash on Windows (0104 D2, phase 3b): backsight's Windows hook
// commands are sh-form (phase 3a), so they must run through Git Bash. Vibe
// 3.2.10 resolves the hook shell itself by auto-detection —
// host_command_environment_mode() (vibe/utils/platform.py) returns
// "git_bash" when a bash.exe is discoverable and "powershell" otherwise,
// verified by running it on the Windows VM — so no config edit is needed:
// with Git Bash present Vibe runs the sh-form commands via bash.exe -c,
// and without it they would run under PowerShell and fail. The install
// therefore refuses when no bash.exe is discoverable. This file mirrors
// Vibe's discovery so the check agrees with what Vibe would find.

// VibeGitBashProbe is what the Git Bash discovery reads (Windows; injected
// so tests describe any machine): the environment — Getenv answers
// case-insensitively, as Windows does — and whether a file exists.
type VibeGitBashProbe struct {
	Getenv func(string) string
	Exists func(path string) bool
}

// VibeGitBash is the bash.exe Vibe runs a git_bash hook command through,
// "" when none is found. It mirrors Vibe's own discovery
// (get_windows_bash_path, vibe/utils/platform.py, verified on 3.2.10):
// bash.exe in an absolute PATH entry — skipping the WSL launcher's System32
// and the WindowsApps stub, so a real Git Bash listed after them still
// wins — then beside the git.exe PATH finds (<git root>/bin/bash.exe, then
// <git root>/usr/bin/bash.exe), then Git for Windows' standard install
// folders under ProgramFiles, ProgramFiles(x86) and LOCALAPPDATA
// (Git/bin/bash.exe, Programs/Git/bin/bash.exe).
func VibeGitBash(p VibeGitBashProbe) string {
	for _, dir := range vibePathEntries(p.Getenv("PATH")) {
		candidate := vibeWinJoin(dir, "bash.exe")
		if !p.Exists(candidate) {
			continue
		}
		norm := strings.ToLower(strings.ReplaceAll(candidate, `\`, "/"))
		if strings.Contains(norm, "/system32/bash.exe") || strings.Contains(norm, "/windowsapps/bash.exe") {
			continue // the WSL launcher and the WindowsApps stub are not Git Bash
		}
		return candidate
	}
	if git := vibeFindOnPath(p, "git.exe"); git != "" {
		root := vibeWinDir(vibeWinDir(git))
		for _, rel := range [][]string{{"bin", "bash.exe"}, {"usr", "bin", "bash.exe"}} {
			if candidate := vibeWinJoin(root, rel...); p.Exists(candidate) {
				return candidate
			}
		}
	}
	for _, variable := range []string{"ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
		root := p.Getenv(variable)
		if root == "" {
			continue
		}
		for _, rel := range [][]string{{"Git", "bin", "bash.exe"}, {"Programs", "Git", "bin", "bash.exe"}} {
			if candidate := vibeWinJoin(root, rel...); p.Exists(candidate) {
				return candidate
			}
		}
	}
	return ""
}

// vibeFindOnPath is the first absolute PATH entry holding name ("" when
// none), as Vibe's _find_on_path.
func vibeFindOnPath(p VibeGitBashProbe, name string) string {
	for _, dir := range vibePathEntries(p.Getenv("PATH")) {
		if candidate := vibeWinJoin(dir, name); p.Exists(candidate) {
			return candidate
		}
	}
	return ""
}

// vibePathEntries are the absolute, unquoted entries of a Windows PATH
// (;-separated whatever the host OS), as Vibe's _path_matches yields.
func vibePathEntries(searchPath string) []string {
	var out []string
	for _, entry := range strings.Split(searchPath, ";") {
		folder := strings.Trim(entry, `"`)
		if vibeWinAbs(folder) {
			out = append(out, folder)
		}
	}
	return out
}

// vibeWinAbs reports a Windows-absolute folder: a drive with a root
// (C:\…), or a UNC path (\\server\share\…). A rooted path without a drive
// (\…) sits on the current drive and is not absolute, as pathlib reads it.
func vibeWinAbs(p string) bool {
	if strings.HasPrefix(p, `\\`) {
		return true
	}
	return len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') &&
		(p[0] >= 'a' && p[0] <= 'z' || p[0] >= 'A' && p[0] <= 'Z')
}

// vibeWinJoin and vibeWinDir handle Windows paths whatever the OS the code
// is tested on (doctor's winJoin and winDir, for the harness).
func vibeWinJoin(dir string, parts ...string) string {
	return strings.TrimRight(dir, `\/`) + `\` + strings.Join(parts, `\`)
}

func vibeWinDir(p string) string {
	p = strings.TrimRight(p, `\/`)
	if i := strings.LastIndexAny(p, `\/`); i >= 0 {
		return p[:i]
	}
	return ""
}
