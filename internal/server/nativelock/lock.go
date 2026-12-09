// Package nativelock carries the native runtime's pins (decision 0078):
// the hash-locked Python set Hindsight runs from, the Python and uv that
// install it, and pg0's versions. It never imports package server (ruling
// R8): the lock's agreement with the server's pinned image is tested there.
package nativelock

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

// Requirements is the lock scripts/native-lock.sh wrote from the pinned
// Hindsight image, with the versions overrides.txt sets in place of the
// image's (each recorded in the header): its header, then every package
// with its hashes, for
// `uv pip install --require-hashes --no-deps`. A testhooks build may load
// another file in its place (TestLock).
//
//go:embed requirements-linux-amd64.txt
var Requirements []byte

// WindowsRequirements is the Windows lock (`scripts/native-lock.sh
// --platform windows`): the Linux lock's versions for every package both
// hold, plus the Windows-only ones (msvc-runtime, winloop, ...).
//
//go:embed requirements-windows-amd64.txt
var WindowsRequirements []byte

// history is every native version backsight has carried, oldest first,
// "<platform> <x.y.z>-<hash12>" per line (scripts/native-lock.sh appends
// each lock it writes): what orders two locks of one Hindsight release.
//
//go:embed history.txt
var history []byte

// History is goos's native versions, oldest first; its last is the
// current lock's.
func History(goos string) []string { return historyOf(history)[goos] }

// CompareLocks orders two native versions by their place in the history:
// (-1|0|1, true) when both are one platform's, (0, false) when either is
// not listed (a newer binary's lock, a test build's).
func CompareLocks(a, b string) (int, bool) { return compareIn(history, a, b) }

func compareIn(history []byte, a, b string) (int, bool) {
	for _, vs := range historyOf(history) {
		i, j := slices.Index(vs, a), slices.Index(vs, b)
		if i >= 0 && j >= 0 {
			return cmp.Compare(i, j), true
		}
	}
	return 0, false
}

// historyOf is each platform's versions in a history, oldest first;
// comments, blank and malformed lines skipped (a test refuses the latter).
func historyOf(history []byte) map[string][]string {
	out := map[string][]string{}
	for _, line := range strings.Split(string(history), "\n") {
		goos, v, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || strings.HasPrefix(goos, "#") {
			continue
		}
		out[goos] = append(out[goos], v)
	}
	return out
}

// Platform is one OS's pins: its lock and the uv archive that installs it.
type Platform struct {
	GOOS         string
	Requirements []byte
	UVAsset      string
	UVSHA256     string
}

// For is the pins of goos: Windows has its own lock and uv zip, every other
// GOOS the Linux ones (the native runtime exists on linux and windows only).
func For(goos string) Platform {
	if goos == "windows" {
		return Platform{GOOS: "windows", Requirements: WindowsRequirements, UVAsset: UVWindowsAsset, UVSHA256: UVWindowsSHA256}
	}
	return Platform{GOOS: "linux", Requirements: Requirements, UVAsset: UVAsset, UVSHA256: UVSHA256}
}

// pg0 and the Postgres it runs (Task 1, decision 0078).
const (
	PG0      = "0.18.1"
	Postgres = "PostgreSQL 18.7, pgvector 0.8.7"
	// PGInstallation is the directory pg0 extracts its Postgres to, in
	// ~/.pg0/installation.
	PGInstallation = "18.7.0"
)

func init() { applyTestLock(testLock(), runtime.GOOS) }

// applyTestLock loads the lock file p, when set, in place of goos's own
// lock: Windows' on Windows (the native chain's upgrade there installs a
// second version from it), the Linux one elsewhere.
func applyTestLock(p, goos string) {
	if p == "" {
		return
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		panic(fmt.Sprintf("nativelock.TestLock: %v", err))
	}
	if goos == "windows" {
		WindowsRequirements = raw
		return
	}
	Requirements = raw
}

// header is the value of the lock's "# key: value" line.
func (p Platform) header(key string) string {
	sc := bufio.NewScanner(bytes.NewReader(p.Requirements))
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "#") {
			break // the header is the leading comment block
		}
		if v, ok := strings.CutPrefix(line, "# "+key+": "); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// overrideRE is a "# override: name==version (image: version)" header
// line's name and version.
var overrideRE = regexp.MustCompile(`^# override: ([A-Za-z0-9][A-Za-z0-9._-]*)==(\S+) \(image: [^)]+\)$`)

// Overrides maps each package the lock pins away from its image's version
// (overrides.txt, recorded in the header by scripts/native-lock.sh) to the
// version the lock holds. Normalised names.
func (p Platform) Overrides() map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(p.Requirements))
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "#") {
			break
		}
		if m := overrideRE.FindStringSubmatch(line); m != nil {
			out[Normalize(m[1])] = m[2]
		}
	}
	return out
}

// Image is the Hindsight image the lock was made from.
func (p Platform) Image() string { return p.header("image") }

// Python is the Python the lock installs into ("3.11.18").
func (p Platform) Python() string {
	v, _, _ := strings.Cut(p.header("python"), " ")
	return v
}

// Hindsight is the hindsight-api-slim version the lock installs.
func (p Platform) Hindsight() string { return p.Versions()["hindsight-api-slim"] }

// The package-level functions read the running OS's pins.
func Image() string     { return For(runtime.GOOS).Image() }
func Python() string    { return For(runtime.GOOS).Python() }
func Hindsight() string { return For(runtime.GOOS).Hindsight() }
func Hash12() string    { return For(runtime.GOOS).Hash12() }
func Versions() map[string]string {
	return For(runtime.GOOS).Versions()
}

// Hash12 is the first 12 hex digits of the lock's sha256: a native
// install's version is Hindsight() + "-" + Hash12().
func (p Platform) Hash12() string {
	sum := sha256.Sum256(p.Requirements)
	return hex.EncodeToString(sum[:])[:12]
}

// requirementRE is a requirement's name (extras dropped) and version.
var requirementRE = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._-]*)(?:\[[^\]]*\])?==([^ ;\\]+)`)

// Versions maps each locked package's normalised name to its version.
func (p Platform) Versions() map[string]string {
	out := map[string]string{}
	for _, req := range requirementLines(p.Requirements) {
		if m := requirementRE.FindStringSubmatch(req); m != nil {
			out[Normalize(m[1])] = m[2]
		}
	}
	return out
}

var separators = regexp.MustCompile(`[-_.]+`)

// Normalize is a package name as PEP 503 compares them.
func Normalize(name string) string { return separators.ReplaceAllString(strings.ToLower(name), "-") }

// requirementLines are the lock's requirements, each with its
// continuation lines (hashes) joined, comments and blank lines dropped.
func requirementLines(raw []byte) []string {
	var out []string
	cur := ""
	for _, line := range strings.Split(string(raw), "\n") {
		t := strings.TrimSpace(line)
		if cur == "" && (t == "" || strings.HasPrefix(t, "#")) {
			continue
		}
		if more, ok := strings.CutSuffix(t, "\\"); ok {
			cur += strings.TrimSpace(more) + " "
			continue
		}
		out = append(out, cur+t)
		cur = ""
	}
	if cur != "" {
		out = append(out, strings.TrimSpace(cur))
	}
	return out
}
