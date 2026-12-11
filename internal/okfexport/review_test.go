package okfexport

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/hindsight"
)

// What appears under the folder's name while the export is written is the
// user's: the export fails, leaves it as it is and takes its own files away.
func TestWhatAppearsAtTheTargetMeanwhileIsLeftAlone(t *testing.T) {
	x := newExport(t, testBank(), Options{})
	for name, c := range map[string]struct {
		put  func(target string) error
		kept func(target string) bool
	}{
		"a file": {
			func(p string) error { return os.WriteFile(p, []byte("mine"), 0o600) },
			func(p string) bool { raw, err := os.ReadFile(p); return err == nil && string(raw) == "mine" },
		},
		"a link": {
			func(p string) error { return os.Symlink(filepath.Dir(p), p) },
			func(p string) bool { st, err := os.Lstat(p); return err == nil && st.Mode()&os.ModeSymlink != 0 },
		},
		"a folder in use": {
			func(p string) error {
				return errors.Join(os.Mkdir(p, 0o700), os.WriteFile(filepath.Join(p, "mine"), nil, 0o600))
			},
			func(p string) bool { _, err := os.Stat(filepath.Join(p, "mine")); return err == nil },
		},
	} {
		for _, emptyFirst := range []bool{false, true} {
			parent := t.TempDir()
			target := filepath.Join(parent, "out")
			if emptyFirst {
				if err := os.Mkdir(target, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			placed, denied := false, error(nil)
			err := x.Write(watched{context.Background(), func() error {
				if !placed {
					placed = true
					_ = os.Remove(target)
					denied = c.put(target)
				}
				return nil
			}}, target, exportedAt, "1")
			if denied != nil {
				t.Logf("%s: %v", name, denied) // links need a right on Windows
				continue
			}
			if err == nil || !c.kept(target) {
				t.Errorf("%s (empty folder first: %t): err %v, kept %t", name, emptyFirst, err, c.kept(target))
			}
			if entries, _ := os.ReadDir(parent); len(entries) != 1 {
				t.Errorf("%s: left %v", name, entries)
			}
		}
	}
}

// Project b's fact was summed up in project a's observation alone (its
// document moved since): its text is withheld there, so b has to say it is
// in no file, and b is a project the memory holds.
func TestAFactShownNowhereIsCountedInItsProject(t *testing.T) {
	b := testBank()
	f := b.Facts[idF1]
	f.Tags = []string{"project:b"}
	b.Facts[idF1] = f
	x := newExport(t, b, Options{})
	left := map[string]int{}
	for _, g := range x.Groups {
		left[g.Project] = g.FactsLeftOut
	}
	if left["b"] != 1 || left["a"] != 1 || x.FactsLeftOut != 2 {
		t.Errorf("left out: %v, %d in all", left, x.FactsLeftOut)
	}
	files := readTree(t, export(t, b, Options{}))
	if bad := checkFormat(files); len(bad) > 0 {
		t.Errorf("format: %q", bad)
	}
	if !strings.Contains(files["projects/b/about.md"], "1 fact") {
		t.Errorf("b's about.md:\n%s", files["projects/b/about.md"])
	}
	x = newExport(t, b, Options{Projects: []string{"b"}})
	if len(x.Groups) != 1 || x.Groups[0].Project != "b" || x.FactsLeftOut != 1 {
		t.Errorf("only b: %+v", x.Report)
	}
}

// A project the memory names only beside another one is a project it
// holds, and an export limited to it counts a fact that only a file left
// out shows.
func TestAProjectOfSharedMemoriesOnlyIsKnown(t *testing.T) {
	o, f := memory(idA1, "shared", "project:a", "project:b"), memory(idF1, "fact of b", "project:b")
	o.SourceMemoryIDs = []string{idF1}
	b := &Bank{Observations: []hindsight.Memory{o}, Facts: map[string]hindsight.Memory{idF1: f}}
	if x := newExport(t, b, Options{}); x.FactsLeftOut != 0 {
		t.Errorf("a fact shown in %s is counted as left out", severalDir)
	}
	if x := newExport(t, b, Options{Projects: []string{"b"}}); x.FactsLeftOut != 1 {
		t.Errorf("only b: %+v", x.Report)
	}
	files := readTree(t, export(t, b, Options{Projects: []string{"a"}}))
	if files["projects/a/about.md"] == "" || !strings.Contains(files["index.md"], "memories of several projects") {
		t.Errorf("only a:\n%s", files["index.md"])
	}
}

// An invisible character inside a secret does not hide it from the
// redaction, wherever the secret is.
func TestASecretSplitByAnInvisibleCharacterIsMasked(t *testing.T) {
	half := strings.Repeat("a1B2c3D4e5F6", 3)
	for _, r := range []rune{0, 7, 0xAD, 0x200B, 0x200D, 0x200E, 0x202A, 0x2060, 0x2066, 0xFEFF, 0xE0041} {
		secret := "ghp_" + half[:10] + string(r) + half[10:]
		b := testBank()
		b.Observations[0].Text = "in an observation " + secret
		b.Observations[0].Tags = append(b.Observations[0].Tags, "note:"+secret)
		f := b.Facts[idF1]
		f.Text, f.DocumentID, f.Tags = "in a fact "+secret, "conversation:"+secret, append(f.Tags, "kind:"+secret)
		b.Facts[idF1] = f
		b.Pages[0].Name, b.Pages[0].Content, b.Pages[0].ID = "page "+secret, "text "+secret, "p-"+secret
		for _, p := range []string{"one ", "two "} {
			b.Observations = append(b.Observations, memory("a"+p[:1]+"111111-0000-4000-8000-000000000002", "of a project", "project:"+p+secret))
		}
		target := export(t, b, Options{})
		for name, text := range readTree(t, target) {
			if strings.Contains(text, half[10:]) || strings.Contains(strings.ToLower(name), strings.ToLower(half[10:])) {
				t.Errorf("%U: %s holds the secret:\n%s", r, name, text)
			}
		}
		if dirs, _ := os.ReadDir(filepath.Join(target, projectsDir)); len(dirs) != 3 {
			t.Errorf("%U: %d projects, want 3: %v", r, len(dirs), dirs)
		}
	}
}

// A page the server has not written yet has no file, and is counted.
func TestABlankPageIsLeftOutAndCounted(t *testing.T) {
	b := testBank()
	b.Pages = append(b.Pages, hindsight.MentalModel{ID: "blank", Name: "blank", Content: " \n", Tags: []string{"project:a"}})
	x := newExport(t, b, Options{})
	if x.Pages != 1 || x.PagesBlank != 1 {
		t.Errorf("%d pages, %d blank", x.Pages, x.PagesBlank)
	}
	files := readTree(t, export(t, b, Options{}))
	if _, ok := files["projects/a/pages/blank.md"]; ok || !strings.Contains(files["projects/a/about.md"], "1 page the server has not written yet") {
		t.Errorf("about.md:\n%s", files["projects/a/about.md"])
	}
}

// Windows opens a device for these names, with any extension, whatever the
// folder.
func TestNoNameIsAWindowsDevice(t *testing.T) {
	devices := []string{"con", "prn", "aux", "nul"}
	for _, d := range "0123456789" {
		devices = append(devices, "com"+string(d), "lpt"+string(d))
	}
	for _, d := range devices {
		for _, name := range []string{d, strings.ToUpper(d), d + ".txt", d + ".", " " + d, d + ".a.b"} {
			got := safeName(name)
			stem, _, _ := strings.Cut(got, ".")
			if slices.Contains(devices, strings.TrimSpace(stem)) {
				t.Errorf("safeName(%q) = %q", name, got)
			}
		}
	}
}

// Once interrupted, Write formats nothing more: it stops within the memory
// at hand, not after all of them.
func TestAnInterruptStopsTheFormatting(t *testing.T) {
	b := &Bank{Facts: map[string]hindsight.Memory{}}
	for i := range 2000 {
		b.Observations = append(b.Observations, memory(idOf(i), "text", "project:a"))
	}
	x := newExport(t, b, Options{})
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	allocs := testing.AllocsPerRun(1, func() {
		if err := x.Write(ctx, filepath.Join(dir, "out"), exportedAt, "1"); !errors.Is(err, context.Canceled) {
			t.Errorf("err %v", err)
		}
	})
	if allocs > 2000 {
		t.Errorf("%.0f allocations after the interrupt", allocs)
	}
}

func TestTheSharedPoolIsChosenByAnyOfItsNames(t *testing.T) {
	b := &Bank{Observations: []hindsight.Memory{memory(idOf(1), "x", "project:.claude"), memory(idOf(2), "y", "project:jane"), memory(idOf(3), "z", "project:b")}}
	opt := Options{Pool: true, Transverse: []string{".claude", "jane", "unused"}}
	if x := newExport(t, b, opt); len(x.Groups) != 2 || x.Observations != 2 {
		t.Errorf("%+v", x.Report)
	}
	b.Observations = b.Observations[2:]
	var unknown UnknownProjectError
	if _, err := New(context.Background(), b, opt, nil); !errors.As(err, &unknown) {
		t.Errorf("no shared pool in the memory: %v", err)
	}
}

// A project that does not exist is said before the long search for secrets.
func TestAnUnknownProjectIsSaidFirst(t *testing.T) {
	var said []string
	_, err := New(context.Background(), testBank(), Options{Projects: []string{"nope"}}, func(s string) { said = append(said, s) })
	if err == nil || len(said) != 0 {
		t.Errorf("err %v after %q", err, said)
	}
}

func TestAFolderThatCannotBeReplacedIsRefusedFirst(t *testing.T) {
	dir := t.TempDir()
	if err := CheckTarget(filepath.Join(dir, strings.Repeat("n", 240))); !errors.Is(err, ErrTarget) {
		t.Errorf("a name with no room for .partial-: %v", err)
	}
	if err := CheckTarget(filepath.Join(dir, strings.Repeat("n", 236))); err != nil {
		t.Errorf("a name with just enough: %v", err)
	}
	if err := CheckTarget(filepath.VolumeName(dir) + string(filepath.Separator)); !errors.Is(err, ErrTarget) {
		t.Errorf("a root: %v", err)
	}
	mount := filepath.Join(dir, "mount")
	if err := os.Mkdir(mount, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckTarget(mount); err != nil {
		t.Errorf("a plain empty folder: %v", err)
	}
	old := mountPoint
	mountPoint = func(p string) bool { return p == mount }
	t.Cleanup(func() { mountPoint = old })
	if err := CheckTarget(mount); !errors.Is(err, ErrTarget) {
		t.Errorf("a mount point: %v", err)
	}
}
