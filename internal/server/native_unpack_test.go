package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/server/nativelock"
	"github.com/Barben360/backsight/internal/testtool"
)

// pg0Of is the pg0 a venv carries.
func pg0Of(venv string) string {
	return filepath.Join(venv, "lib", "python3.11", "site-packages", "pg0", "bin", "pg0")
}

// runsPG0: the call runs pg0, directly or in a systemd-run script.
func runsPG0(c toolCall) bool {
	if filepath.Base(c.Path) == "pg0" {
		return true
	}
	return c.Path == "systemd-run" && len(c.Args) > 0 && strings.Contains(c.Args[len(c.Args)-1], "/pg0 ")
}

// missingIs127 fails a call the way the shell does when the program is not
// there: an absolute tool path, or a program a systemd-run script runs,
// that does not exist exits 127.
func missingIs127(c toolCall) error {
	if filepath.IsAbs(c.Path) && !exists(c.Path) {
		return errors.New("exit status 127: " + c.Path + ": not found")
	}
	if c.Path != "systemd-run" || len(c.Args) == 0 {
		return nil
	}
	for _, w := range strings.Fields(c.Args[len(c.Args)-1]) {
		w = strings.Trim(w, "'")
		if filepath.IsAbs(w) && strings.Contains(w, "/bin/") && !strings.HasPrefix(w, "/bin/") && !exists(w) {
			return errors.New("exit status 127: " + w + ": not found")
		}
	}
	return nil
}

// fetchedButPG is a native root as a first switch to native finds it
// after the venv was built: uv, Python, the venv (with its pg0, carrying
// bundles; none: the pinned PostgreSQL's and pgvector's) and the models,
// and no .pg0 under home/.
func fetchedButPG(t *testing.T, n Native, bundles ...[]byte) {
	t.Helper()
	installedUV(t, n)
	touch(t, n.PythonBin(), 0o755)
	completeVenv(t, n, n.Version())
	testtool.WritePG0(t, pg0Of(n.VenvDir(n.Version())), nativelock.PGInstallation, bundles...)
	touch(t, filepath.Join(n.HF(), modelsDone), 0o644)
	if err := os.WriteFile(filepath.Join(n.HF(), modelsDone), []byte(nativelock.Hash12()+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func installation(n Native) string {
	return filepath.Join(n.Home(), ".pg0", "installation", nativelock.PGInstallation)
}

// The bug a real round trip found: pg0 extracts its Postgres at its first
// start only, and a switch to native verifies the archive with those
// binaries before anything starts. Fetch unpacks it. Since issue 412 it
// does so from the pg0 binary without running pg0, whose start puts the
// bundle's libreadline on /bin/sh's loader path: the installation is what
// pg0 0.18.1 extracts (bin/ executable, the system's libstdc++, links
// kept, pgvector's files in lib/ and share/extension/), and no instance,
// the server's included, is touched.
func TestNativeFetchUnpacksPostgres(t *testing.T) {
	testtool.SkipWindows(t, "linux-only: the extraction from pg0's binary (Windows: unpackPostgresWindows' tests)")
	tools := &fakeTools{Fail: missingIs127}
	n := newNative(t, tools)
	fetchedButPG(t, n)
	if exists(filepath.Join(n.Home(), ".pg0")) {
		t.Fatal("the fixture already has .pg0")
	}
	// The server's own instance, were there one, is never touched.
	keep := filepath.Join(n.InstanceDir(), "data", "PG_VERSION")
	touch(t, keep, 0o600)

	if err := n.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	inst := installation(n)
	for _, b := range testtool.PG0Tools {
		p := filepath.Join(inst, "bin", b)
		st, err := os.Stat(p)
		if err != nil {
			t.Errorf("%s missing after Fetch", p)
			continue
		}
		if st.Mode().Perm() != 0o755 {
			t.Errorf("%s mode %v, want 0755 (pg0 makes bin/ executable)", p, st.Mode().Perm())
		}
		if raw, _ := os.ReadFile(p); string(raw) != "#!/bin/sh\n# "+b+" "+nativelock.PGInstallation+"\n" {
			t.Errorf("%s holds %q, not the bundle's", p, raw)
		}
	}
	for p, want := range map[string]string{
		"lib/libpq.so.5":                    "libpq " + nativelock.PGInstallation, // through its symbolic link
		"lib/vector.so":                     "vector 0.8.7",
		"share/extension/vector.control":    "default_version = '0.8.7'\n",
		"share/extension/vector--0.8.7.sql": "CREATE TYPE vector;\n",
		"share/timezone/Europe/Skopje":      "TZif", // a hard link
		"lib/libreadline.so.8":              "readline 8.2",
		pgUnpacked:                          nativelock.PG0 + "\n",
	} {
		if raw, err := os.ReadFile(filepath.Join(inst, filepath.FromSlash(p))); err != nil || string(raw) != want {
			t.Errorf("%s = %q, %v; want %q", p, raw, err, want)
		}
	}
	if l, err := os.Readlink(filepath.Join(inst, "lib", "libpq.so.5")); err != nil || l != "libpq.so.5.18" {
		t.Errorf("lib/libpq.so.5 links to %q (%v), want libpq.so.5.18", l, err)
	}
	for _, p := range []string{"lib/libstdc++.so.6", "README.md", "lib/README.md"} {
		if exists(filepath.Join(inst, filepath.FromSlash(p))) {
			t.Errorf("%s extracted: pg0 leaves it out", p)
		}
	}
	if st, err := os.Stat(filepath.Join(inst, "lib", "vector.so")); err != nil || st.Mode().Perm() != 0o755 {
		t.Errorf("lib/vector.so: %v %v, want 0755", st, err)
	}
	if exists(inst + ".partial") {
		t.Error("the partial extraction is left")
	}
	if slices.ContainsFunc(tools.Calls, runsPG0) {
		t.Errorf("pg0 ran: %+v", tools.Calls)
	}
	if len(tools.Calls) != 0 {
		t.Errorf("calls %+v, want none (everything else present, the unpack runs nothing)", tools.Calls)
	}
	if exists(filepath.Join(n.Home(), ".pg0", "instances", pgUnpackInstance)) {
		t.Error("a throwaway instance exists")
	}
	if !exists(keep) {
		t.Error("the hindsight instance was touched")
	}
	testtool.RequirePrivate(t, n.Home())

	t.Run("present, nothing runs", func(t *testing.T) {
		stray := filepath.Join(inst, "lib", "kept.so")
		touch(t, stray, 0o644)
		before := len(tools.Calls)
		if err := n.Fetch(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(tools.Calls) != before || !exists(stray) {
			t.Errorf("ran %+v, or unpacked again (stray file gone: %v)", tools.Calls[before:], !exists(stray))
		}
	})

	t.Run("one binary missing, unpacked again", func(t *testing.T) {
		if err := os.Remove(filepath.Join(inst, "bin", "pg_controldata")); err != nil {
			t.Fatal(err)
		}
		stray := filepath.Join(inst, "lib", "half-written.so")
		touch(t, stray, 0o644)
		if err := n.Fetch(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !isRegular(filepath.Join(inst, "bin", "pg_controldata")) || exists(stray) {
			t.Errorf("not unpacked again from nothing: pg_controldata %v, the partial one's stray file %v",
				isRegular(filepath.Join(inst, "bin", "pg_controldata")), exists(stray))
		}
	})
}

// A pg0 that does not carry what the native runtime runs, or a cancelled
// unpack, is an error naming what is missing; it leaves neither an
// installation nor a partial one, and the next Fetch starts over.
func TestNativeFetchUnpackFailure(t *testing.T) {
	testtool.SkipWindows(t, "linux-only: the extraction from pg0's binary")
	pg := func() []byte { return testtool.PG0Bundle(nativelock.PGInstallation) }
	top := "postgresql-" + nativelock.PGInstallation + "-x86_64-unknown-linux-gnu/"
	// pgTools is a PostgreSQL archive with every tool, entries then.
	pgTools := func(entries ...testtool.TarEntry) []byte {
		es := []testtool.TarEntry{{Name: top, Dir: true}}
		es = append(es, entries...)
		for _, b := range testtool.PG0Tools {
			es = append(es, testtool.TarEntry{Name: top + "bin/" + b, Body: "x"})
		}
		return testtool.TarGz(es)
	}
	// installations is where the extraction's directory lies: what an
	// escape would reach first.
	installations := func(n Native) string { return filepath.Dir(installation(n)) }
	for _, tc := range []struct {
		name    string
		bundles func() [][]byte
		cancel  bool
		want    []string
		// outside makes what an escape would write into, and names what
		// must not exist after the failure.
		outside func(t *testing.T, n Native) []string
	}{
		{"another PostgreSQL", func() [][]byte {
			return [][]byte{testtool.PG0Bundle("18.1.0"), testtool.VectorBundle()}
		}, false, []string{"no PostgreSQL " + nativelock.PGInstallation + " bundle", "pg0"}, nil},
		{"no pgvector", func() [][]byte { return [][]byte{pg()} }, false, []string{"no pgvector bundle"}, nil},
		{"pgvector without its control file", func() [][]byte {
			return [][]byte{pg(), testtool.TarGz([]testtool.TarEntry{{Name: "pgvector-x86_64-unknown-linux-gnu-pg18/lib/vector.so", Body: "v"}})}
		}, false, []string{"vector.control"}, nil},
		{"no psql", func() [][]byte {
			top := "postgresql-" + nativelock.PGInstallation + "-x86_64-unknown-linux-gnu/"
			var es []testtool.TarEntry
			for _, b := range testtool.PG0Tools {
				if b != "psql" {
					es = append(es, testtool.TarEntry{Name: top + "bin/" + b, Body: "x"})
				}
			}
			return [][]byte{testtool.TarGz(es), testtool.VectorBundle()}
		}, false, []string{"carries no " + filepath.Join("bin", "psql")}, nil},
		{"an entry outside the archive", func() [][]byte {
			top := "postgresql-" + nativelock.PGInstallation + "-x86_64-unknown-linux-gnu/"
			return [][]byte{testtool.TarGz([]testtool.TarEntry{{Name: top, Dir: true}, {Name: top + "../../escaped", Body: "x"}}), testtool.VectorBundle()}
		}, false, []string{"leaves the archive"}, nil},
		{"a link outside the archive", func() [][]byte {
			top := "postgresql-" + nativelock.PGInstallation + "-x86_64-unknown-linux-gnu/"
			return [][]byte{testtool.TarGz([]testtool.TarEntry{{Name: top, Dir: true}, {Name: top + "lib/evil", Symlink: "../../../../escaped"}}), testtool.VectorBundle()}
		}, false, []string{"outside the archive"}, nil},
		{name: "a chain of links climbing out", bundles: func() [][]byte {
			// d/a is the extraction's own directory, d/a/s then its
			// parent's outside/: each link's text stays inside.
			return [][]byte{pgTools(
				testtool.TarEntry{Name: top + "d/a", Symlink: ".."},
				testtool.TarEntry{Name: top + "d/a/s", Symlink: "../outside"},
				testtool.TarEntry{Name: top + "s/pwned", Body: "x"},
			), testtool.VectorBundle()}
		}, want: []string{"outside the archive"}, outside: func(t *testing.T, n Native) []string {
			if err := os.MkdirAll(filepath.Join(installations(n), "outside"), 0o755); err != nil {
				t.Fatal(err)
			}
			return []string{filepath.Join(installations(n), "outside", "pwned"), filepath.Join(installations(n), "s")}
		}},
		{name: "a hard link to a file outside", bundles: func() [][]byte {
			return [][]byte{pgTools(testtool.TarEntry{Name: top + "bin/x", Link: top + "../../x"}), testtool.VectorBundle()}
		}, want: []string{"outside the archive"}, outside: func(t *testing.T, n Native) []string {
			touch(t, filepath.Join(n.Home(), ".pg0", "x"), 0o644) // what top/../../x names once the top is stripped bare
			return []string{filepath.Join(installation(n)+".partial", "bin", "x")}
		}},
		{name: "a lib/ linked outside, then pgvector", bundles: func() [][]byte {
			return [][]byte{pgTools(
				testtool.TarEntry{Name: top + "d/a", Symlink: ".."},
				testtool.TarEntry{Name: top + "lib", Symlink: "d/a/vlib"},
			), testtool.VectorBundle()}
		}, want: []string{"outside the archive"}, outside: func(t *testing.T, n Native) []string {
			if err := os.MkdirAll(filepath.Join(installations(n), "vlib"), 0o755); err != nil {
				t.Fatal(err)
			}
			return []string{filepath.Join(installations(n), "vlib", "vector.so")}
		}},
		{name: "pgvector for another PostgreSQL major", bundles: func() [][]byte {
			return [][]byte{pg(), testtool.TarGz([]testtool.TarEntry{{Name: "pgvector-x86_64-unknown-linux-gnu-pg17/share/extension/vector.control", Body: "v"}})}
		}, want: []string{"no pgvector bundle (pgvector-x86_64-unknown-linux-gnu-pg18)"}},
		{name: "two pgvector bundles", bundles: func() [][]byte {
			return [][]byte{pg(), testtool.VectorBundle(), testtool.VectorBundle()}
		}, want: []string{"2 of the pgvector bundle"}},
		{name: "two PostgreSQL bundles", bundles: func() [][]byte {
			return [][]byte{pg(), pg(), testtool.VectorBundle()}
		}, want: []string{"2 of the PostgreSQL " + nativelock.PGInstallation + " bundle"}},
		{"cancelled", func() [][]byte { return nil }, true, []string{"context canceled"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools := &fakeTools{}
			n := newNative(t, tools)
			fetchedButPG(t, n, tc.bundles()...)
			var outside []string
			if tc.outside != nil {
				outside = tc.outside(t, n)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			err := n.unpackPostgres(ctx, &strings.Builder{}, n.Version())
			if err == nil {
				t.Fatal("no error")
			}
			for _, w := range append(tc.want, installation(n)) {
				if !tc.cancel && !strings.Contains(err.Error(), w) {
					t.Errorf("the error does not say %q: %v", w, err)
				}
			}
			if tc.cancel && !errors.Is(err, context.Canceled) {
				t.Errorf("err %v, want the cancel", err)
			}
			for _, p := range append([]string{installation(n), installation(n) + ".partial", filepath.Join(n.Root(), "escaped"), filepath.Join(n.Home(), "escaped")}, outside...) {
				if exists(p) {
					t.Errorf("%s left after the failure", p)
				}
			}
			if slices.ContainsFunc(tools.Calls, runsPG0) {
				t.Errorf("pg0 ran: %+v", tools.Calls)
			}
			// The next Fetch, with the pinned pg0, starts over and passes.
			fetchedButPG(t, n)
			if err := n.unpackPostgres(context.Background(), &strings.Builder{}, n.Version()); err != nil || n.pgMissing() != "" {
				t.Errorf("unpack after the failure: %v, missing %q", err, n.pgMissing())
			}
		})
	}
}

// What an older backsight's unpack left when it was killed (its unit,
// still running pg0, its throwaway instance and TMPDIR): the unit is
// stopped before they are removed, and the server's instance is kept.
func TestNativeFetchUnpackClearsAnOlderUnpack(t *testing.T) {
	testtool.SkipWindows(t, "linux-only: the unpack unit")
	tools := &fakeTools{}
	n := newNative(t, tools)
	sys := &orderSys{n: n}
	n.Sys = sys
	fetchedButPG(t, n)
	for _, d := range []string{filepath.Join(n.Home(), "tmp-unpack", ".tmpXyZ"), filepath.Join(n.Home(), ".pg0", "instances", pgUnpackInstance, "data")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	keep := filepath.Join(n.InstanceDir(), "data", "PG_VERSION")
	touch(t, keep, 0o600)
	if err := n.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(sys.stopped) == 0 || !sys.stopped[0] {
		t.Errorf("the older unpack unit was not stopped before its files were removed: %q", sys.calls)
	}
	if !slices.Contains(sys.calls, "systemctl --user reset-failed backsight-pg-unpack.service") {
		t.Errorf("no reset-failed after the stop: %q", sys.calls)
	}
	if exists(filepath.Join(n.Home(), "tmp-unpack")) || exists(filepath.Join(n.Home(), ".pg0", "instances", pgUnpackInstance)) {
		t.Error("the older unpack's TMPDIR or throwaway instance is left")
	}
	if !exists(keep) {
		t.Error("the hindsight instance was touched")
	}
	if n.pgMissing() != "" {
		t.Errorf("%s missing after the unpack", n.pgMissing())
	}
}

// The switch's verify step on a root that never ran native: before the
// fix VerifyDump ran <installation>/bin/initdb, which was not there (exit
// 127). After Fetch, the switch's download step, it runs.
func TestNativeVerifyDumpAfterFetchOnAFreshRoot(t *testing.T) {
	testtool.SkipWindows(t, "linux-only: the extraction from pg0's binary")
	n, _, tools := nativeFixture(t, secrets)
	n.Tools = tools
	fetchedButPG(t, n)
	withFreePort(t, 28799, 28800)
	sys := &ctxSys{}
	n.Sys = sys
	tools.Fail = missingIs127
	tools.Out = func(c toolCall) []byte {
		if filepath.Base(c.Path) == "psql" && slices.Contains(c.Args, "select count(*) from documents") {
			return []byte("3\n")
		}
		return nil
	}
	if err := n.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	counts, err := n.VerifyDump(context.Background(), filepath.Join(t.TempDir(), "db.dump"), []string{"documents"})
	if err != nil || counts["documents"] != 3 {
		t.Fatalf("VerifyDump after Fetch = %v, %v", counts, err)
	}
	for _, c := range tools.Calls {
		if c.Path == "systemd-run" && strings.Contains(strings.Join(c.Args, " "), "--name hindsight") {
			t.Errorf("a unit named the hindsight instance: %q", c.Args)
		}
	}
	if exists(n.InstanceDir()) {
		t.Error("the hindsight instance was created outside ensureInstance")
	}
}

// orderSys is the user manager: it records each call, whether its context
// was live, and, at each stop of the unpack unit, whether an older
// unpack's TMPDIR and throwaway instance were still there (a stop must
// come before their removal).
type orderSys struct {
	n       Native
	calls   []string
	live    []bool
	stopped []bool // at each stop: TMPDIR and instance still there
}

func (s *orderSys) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	s.calls = append(s.calls, line)
	s.live = append(s.live, ctx.Err() == nil)
	if line == "systemctl --user stop backsight-pg-unpack.service" {
		s.stopped = append(s.stopped, exists(filepath.Join(s.n.Home(), "tmp-unpack")) &&
			exists(filepath.Join(s.n.Home(), ".pg0", "instances", "backsight-unpack")))
	}
	return nil, nil
}

// fullInstallation is pg0's Postgres as an older backsight's pg0 left it:
// every file the runtime runs, no backsight marker.
func fullInstallation(t *testing.T, n Native) {
	t.Helper()
	for _, b := range testtool.PG0Tools {
		touch(t, filepath.Join(installation(n), "bin", b), 0o755)
	}
	touch(t, filepath.Join(installation(n), "share", "extension", "vector.control"), 0o644)
}

// An installation is complete when every file the runtime runs is there:
// one an older backsight's pg0 extracted (no marker) is accepted and
// marked; a partial one (a cut extraction, marker or not) is removed and
// unpacked again.
func TestNativeFetchUnpackCompleteness(t *testing.T) {
	testtool.SkipWindows(t, "linux-only: Linux's uv and unpack; Windows' Fetch (uv.exe, copyPostgres) has its own tests")
	for _, tc := range []struct {
		name   string
		setup  func(t *testing.T, n Native)
		unpack bool
	}{
		{"complete without marker", fullInstallation, false},
		{"partial, no pgvector", func(t *testing.T, n Native) {
			fullInstallation(t, n)
			_ = os.Remove(filepath.Join(installation(n), "share", "extension", "vector.control"))
		}, true},
		{"partial, no pg_dump", func(t *testing.T, n Native) {
			fullInstallation(t, n)
			_ = os.Remove(filepath.Join(installation(n), "bin", "pg_dump"))
		}, true},
		{"marked but partial", func(t *testing.T, n Native) {
			fullInstallation(t, n)
			touch(t, filepath.Join(installation(n), ".backsight-unpacked"), 0o644)
			_ = os.Remove(filepath.Join(installation(n), "bin", "psql"))
		}, true},
		{"a cut extraction beside", func(t *testing.T, n Native) {
			touch(t, filepath.Join(installation(n)+".partial", "bin", "initdb"), 0o755)
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tools := &fakeTools{}
			n := newNative(t, tools)
			fetchedButPG(t, n)
			tc.setup(t, n)
			stray := filepath.Join(installation(n), "lib", "half-written.so")
			if exists(installation(n)) {
				touch(t, stray, 0o644)
			}
			if err := n.Fetch(context.Background()); err != nil {
				t.Fatal(err)
			}
			// Unpacked: the bundle's programs replace the fixture's empty ones.
			raw, _ := os.ReadFile(filepath.Join(installation(n), "bin", "initdb"))
			if got := strings.Contains(string(raw), "# initdb "+nativelock.PGInstallation); got != tc.unpack {
				t.Errorf("unpacked %v, want %v", got, tc.unpack)
			}
			if tc.unpack && exists(stray) {
				t.Error("the partial installation's stray file is left")
			}
			if exists(installation(n) + ".partial") {
				t.Error("a partial extraction is left")
			}
			if !isRegular(filepath.Join(installation(n), ".backsight-unpacked")) {
				t.Error("the complete installation is not marked")
			}
			if items, _, _ := n.Downloads(context.Background()); len(items) != 0 {
				t.Errorf("Downloads after Fetch: %q", items)
			}
		})
	}
}
