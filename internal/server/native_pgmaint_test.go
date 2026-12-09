package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/server/nativelock"
)

// maintOut answers the maintenance's queries as a database last run on an
// older PostgreSQL would, else as base: indexes lists the indexes to
// rebuild, vector is pgvector's "installed default" versions, which
// ALTER EXTENSION vector UPDATE brings level.
func maintOut(base func(toolCall) []byte, indexes string, vector *string) func(toolCall) []byte {
	return func(c toolCall) []byte {
		if strings.TrimSuffix(filepath.Base(c.Path), ".exe") == "psql" {
			if slices.Contains(c.Args, "ALTER EXTENSION vector UPDATE") {
				_, def, _ := strings.Cut(*vector, " ")
				*vector = def + " " + def
			}
			last := c.Args[len(c.Args)-1]
			switch {
			case strings.Contains(last, "FROM pg_index"):
				return []byte(indexes)
			case strings.Contains(last, "pg_available_extensions"):
				return []byte(*vector + "\n")
			}
		}
		return base(c)
	}
}

// maintStatements are the statements the maintenance ran: each -c of a
// psql call that rebuilds, analyzes or updates an extension.
func maintStatements(tools *fakeTools) []string {
	var out []string
	for _, c := range tools.Calls {
		if strings.TrimSuffix(filepath.Base(c.Path), ".exe") != "psql" {
			continue
		}
		for i, a := range c.Args {
			if i > 0 && c.Args[i-1] == "-c" && (strings.HasPrefix(a, "REINDEX") || a == "ANALYZE" || strings.HasPrefix(a, "ALTER EXTENSION")) {
				out = append(out, a)
			}
		}
	}
	return out
}

// apiStartAt is the index of the first systemctl call that starts the
// server unit, -1 when none did.
func apiStartAt(n Native, sys *fakeSys) int {
	return slices.IndexFunc(sys.Calls, func(c []string) bool {
		return slices.Contains(c, n.ServerUnit()) && (slices.Contains(c, "start") || slices.Contains(c, "restart") || slices.Contains(c, "--now"))
	})
}

// Issue 412: a database last run on a PostgreSQL before 18.7 (no marker:
// every instance an older backsight made ran 18.1) gets, once, at the
// start server upgrade asks it for, after the database answers and
// before the API starts: a REINDEX of the indexes the 18.2 to 18.7
// release notes name, an ANALYZE, and pgvector's update. The next start
// does none of it.
func TestNativeStartMaintainsAnOlderDatabaseOnce(t *testing.T) {
	ctx := context.Background()
	n, sys, tools := nativeFixture(t, secrets)
	installed(t, n, secrets) // an older backsight's: no marker
	vector := "0.8.5 0.8.7"
	tools.Out = maintOut(dbToolsOut("on"), "public.idx_units_text_trgm\npublic.\"Idx Mixed\"\n", &vector)
	maintAt := -1
	tools.Effect = func(c toolCall) {
		if slices.Contains(c.Args, "ANALYZE") {
			maintAt = len(sys.Calls)
		}
	}
	var reports []PGMaintenance
	var errs []error
	n.Maintain = func(m PGMaintenance, err error) { reports, errs = append(reports, m), append(errs, err) }

	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"REINDEX INDEX public.idx_units_text_trgm", `REINDEX INDEX public."Idx Mixed"`, "ANALYZE", "ALTER EXTENSION vector UPDATE"}
	if got := maintStatements(tools); !slices.Equal(got, want) {
		t.Errorf("statements %q, want %q", got, want)
	}
	if api := apiStartAt(n, sys); maintAt < 0 || api < maintAt {
		t.Errorf("the API started at systemctl call %d, the maintenance ran at %d: want it before the API", api, maintAt)
	}
	for _, c := range tools.Calls {
		if slices.Contains(c.Args, "ANALYZE") && !slices.ContainsFunc(c.Args, func(a string) bool { return strings.HasPrefix(a, "SET statement_timeout") }) {
			t.Errorf("the maintenance runs without a statement timeout: %q", c.Args)
		}
	}
	wantReport := PGMaintenance{To: nativelock.PGInstallation, Reindexed: []string{"public.idx_units_text_trgm", `public."Idx Mixed"`}, Analyzed: true, Vector: "0.8.5 → 0.8.7"}
	if len(reports) != 1 || errs[0] != nil || !slices.Equal(reports[0].Reindexed, wantReport.Reindexed) ||
		reports[0].To != wantReport.To || reports[0].From != "" || !reports[0].Analyzed || reports[0].Vector != wantReport.Vector {
		t.Fatalf("reports %+v %v, want one %+v", reports, errs, wantReport)
	}
	if s := reports[0].String(); !strings.Contains(s, "2 indexes rebuilt") || !strings.Contains(s, "pgvector 0.8.5 → 0.8.7") {
		t.Errorf("summary %q", s)
	}
	// The mark is server upgrade's, once it passed: a rollback must not
	// find one.
	if exists(n.pgMaintainedFile()) {
		t.Error("Start marked the database maintained")
	}

	// Once: marked (the upgrade passed), the next start rebuilds nothing,
	// and pgvector is current.
	if err := n.MarkMaintained(); err != nil {
		t.Fatal(err)
	}
	before := len(tools.Calls)
	if err := n.Start(ctx); err != nil {
		t.Fatal(err)
	}
	tools.Calls = tools.Calls[before:]
	if got := maintStatements(tools); len(got) != 0 || len(reports) != 1 {
		t.Errorf("a second start ran %q, reported %+v", got, reports)
	}
}

// A marker naming a PostgreSQL before 18.7 is due as no marker is; one
// naming 18.7 or later is not.
func TestNativeMaintenanceDueByMarker(t *testing.T) {
	for marker, due := range map[string]bool{"": true, "18.1.0\n": true, "18.6.0\n": true, "18.7.0\n": false, "18.10.0\n": false, "19.0.0\n": false} {
		n, _, _ := nativeFixture(t, secrets)
		if marker != "" {
			if err := os.MkdirAll(n.Root(), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(n.pgMaintainedFile(), []byte(marker), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if got := n.pgMaintenanceDue(); got != due {
			t.Errorf("marker %q: due %v, want %v", marker, got, due)
		}
	}
}

// Only server upgrade asks for it: a start without Maintain neither
// rebuilds nor marks anything.
func TestNativeStartMaintainsOnlyWhenAsked(t *testing.T) {
	n, _, tools := nativeFixture(t, secrets)
	installed(t, n, secrets)
	vector := "0.8.5 0.8.7"
	tools.Out = maintOut(dbToolsOut("on"), "public.idx\n", &vector)
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := maintStatements(tools); len(got) != 0 {
		t.Errorf("a plain start ran %q", got)
	}
	if exists(n.pgMaintainedFile()) {
		t.Error("a plain start marked the database maintained")
	}
}

// A database backsight creates runs on this PostgreSQL from its first
// start: marked maintained, never rebuilt.
func TestNativeNewDatabaseNeedsNoMaintenance(t *testing.T) {
	n, _, tools := nativeFixture(t, secrets)
	rendered(t, n, secrets)
	n.MayCreate = true
	tools.Effect = func(c toolCall) {
		if c.Path == "systemd-run" {
			touch(t, filepath.Join(n.DataDir(), "PG_VERSION"), 0o600)
			_ = os.WriteFile(filepath.Join(n.DataDir(), "fake-sysid"), []byte("42\n"), 0o600)
		}
	}
	vector := "0.8.7 0.8.7"
	tools.Out = maintOut(dbToolsOut("on"), "public.idx\n", &vector)
	var reports []PGMaintenance
	n.Maintain = func(m PGMaintenance, _ error) { reports = append(reports, m) }
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := maintStatements(tools); len(got) != 0 || len(reports) != 0 {
		t.Errorf("a new database got %q, reported %+v", got, reports)
	}
	if raw, err := os.ReadFile(n.pgMaintainedFile()); err != nil || string(raw) != nativelock.PGInstallation+"\n" {
		t.Errorf("marker %q %v", raw, err)
	}
}

// A failed rebuild fails the start before the API starts: nothing is
// marked, so the next upgrade runs it again, and Maintain hears why.
func TestNativeMaintenanceFailureStopsTheStart(t *testing.T) {
	n, sys, tools := nativeFixture(t, secrets)
	installed(t, n, secrets)
	vector := "0.8.5 0.8.7"
	tools.Out = maintOut(dbToolsOut("on"), "public.idx\n", &vector)
	tools.Fail = func(c toolCall) error {
		if slices.Contains(c.Args, "REINDEX INDEX public.idx") {
			return errors.New("exit status 3: ERROR:  could not create unique index \"idx\"")
		}
		return nil
	}
	var errs []error
	n.Maintain = func(_ PGMaintenance, err error) { errs = append(errs, err) }
	err := n.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "could not create unique index") || !strings.Contains(err.Error(), "PostgreSQL "+nativelock.PGInstallation) {
		t.Fatalf("Start = %v, want the rebuild's failure, naming the PostgreSQL", err)
	}
	if len(errs) != 1 || errs[0] == nil {
		t.Errorf("Maintain heard %v", errs)
	}
	if apiStartAt(n, sys) >= 0 {
		t.Error("the API started after a failed maintenance")
	}
	if exists(n.pgMaintainedFile()) {
		t.Error("a failed maintenance marked the database maintained")
	}
}

// After an upgrade passed, the PostgreSQL installations beside the one
// this binary runs go (a rollback runs on this one: nothing needs them);
// the current one always stays.
func TestNativePrunePostgresKeepsTheCurrentOne(t *testing.T) {
	n, _, _ := nativeFixture(t, secrets)
	n.GOOS = runtime.GOOS
	if removed, err := n.PrunePostgres(); err != nil || len(removed) != 0 {
		t.Fatalf("no installation yet: removed %q, %v", removed, err)
	}
	cur := n.installation()
	dir := filepath.Dir(cur)
	for _, p := range []string{filepath.Join(dir, "18.1.0", "bin", "postgres"), filepath.Join(dir, nativelock.PGInstallation+".partial", "bin", "initdb"), filepath.Join(cur, "bin", "postgres")} {
		touch(t, p, 0o755)
	}
	removed, err := n.PrunePostgres()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(dir, "18.1.0"), filepath.Join(dir, nativelock.PGInstallation+".partial")}; !slices.Equal(removed, want) {
		t.Errorf("removed %q, want %q", removed, want)
	}
	if exists(filepath.Join(dir, "18.1.0")) || exists(filepath.Join(dir, nativelock.PGInstallation+".partial")) {
		t.Error("an old installation stays")
	}
	if !isRegular(filepath.Join(cur, "bin", "postgres")) {
		t.Error("the current installation was removed")
	}

	// Only what an unpack names: a directory of someone else's stays.
	for _, d := range []string{"notes", "18.1.0.bak", "18.1"} {
		touch(t, filepath.Join(dir, d, "keep"), 0o644)
	}
	if removed, err := n.PrunePostgres(); err != nil || len(removed) != 0 {
		t.Errorf("removed %q, %v: want nothing but installations", removed, err)
	}
	for _, d := range []string{"notes", "18.1.0.bak", "18.1"} {
		if !exists(filepath.Join(dir, d, "keep")) {
			t.Errorf("%s removed", d)
		}
	}
}
