package server

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/testtool"
)

// setsLoaderPath names where a systemd-run call or a tool's environment
// sets LD_LIBRARY_PATH: an -E, a KEY=value word of its script, or env.
func setsLoaderPath(c toolCall) string {
	for i, a := range c.Args {
		if strings.HasPrefix(a, "LD_LIBRARY_PATH=") {
			return "argument " + a
		}
		if i > 0 && c.Args[i-1] == "-E" && strings.HasPrefix(a, "LD_LIBRARY_PATH") {
			return "-E " + a
		}
	}
	if c.Path == "systemd-run" && len(c.Args) > 0 && strings.Contains(c.Args[len(c.Args)-1], "LD_LIBRARY_PATH=") {
		return "its script"
	}
	if v := envOf(c.Env, "LD_LIBRARY_PATH"); v != "" || slices.ContainsFunc(c.Env, func(kv string) bool { return strings.HasPrefix(kv, "LD_LIBRARY_PATH=") }) {
		return "its environment (" + v + ")"
	}
	return ""
}

// unsetsLoaderPath: a systemd-run call has -p UnsetEnvironment= naming
// LD_LIBRARY_PATH.
func unsetsLoaderPath(c toolCall) bool {
	for i, a := range c.Args {
		if v, ok := strings.CutPrefix(a, "UnsetEnvironment="); ok && i > 0 && c.Args[i-1] == "-p" {
			return slices.Contains(strings.Fields(v), "LD_LIBRARY_PATH")
		}
	}
	return false
}

// Issue 412: PostgreSQL 18.7's bundle ships its own libreadline.so.8, and
// with its lib/ on LD_LIBRARY_PATH /bin/sh (bash linked to readline 8.3)
// dies before running anything, so initdb's `postgres -V` and the units'
// shell steps fail. The bundled programs find their libraries through
// their RUNPATH: nothing backsight renders or starts sets the variable,
// and every unit and transient unsets one the user manager imported.
func TestNativeSetsNoLoaderPath(t *testing.T) {
	testtool.SkipWindows(t, "linux-only: systemd units and transients")
	ctx := context.Background()
	sec := config.Secrets{DBPassword: "dbpw-XYZ", APIKey: "a", UIKey: "u", LLMAPIKey: "l"}
	n, _, tools := nativeFixture(t, sec)
	f := installed(t, n, sec)
	for name, u := range f.Units {
		if strings.Contains(string(u), "LD_LIBRARY_PATH=") {
			t.Errorf("%s sets LD_LIBRARY_PATH:\n%s", name, u)
		}
		if !slices.Contains(strings.Fields(unitLine(u, "UnsetEnvironment")), "LD_LIBRARY_PATH") {
			t.Errorf("%s does not unset LD_LIBRARY_PATH: UnsetEnvironment=%s", name, unitLine(u, "UnsetEnvironment"))
		}
	}

	withFreePort(t, 18890, 18891)
	tools.Effect = dumpEffects(2)
	tools.Out = func(c toolCall) []byte {
		if slices.Contains(c.Args, "select count(*) from documents") {
			return []byte("2\n")
		}
		if filepath.Base(c.Path) == "pg_controldata" {
			return []byte("Database system identifier:           7702339718603615110\n")
		}
		return nil
	}
	work := t.TempDir()
	db := n.Database()
	if _, err := db.Query(ctx, "select 1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Dump(ctx, filepath.Join(work, "db.dump"), []string{"documents"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Restore(ctx, filepath.Join(work, "db.dump")); err != nil {
		t.Fatal(err)
	}
	if _, err := n.ReadIdentity(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := n.VerifyDump(ctx, filepath.Join(work, "db.dump"), []string{"documents"}); err != nil {
		t.Fatal(err)
	}
	if err := n.createInstance(ctx); err != nil {
		t.Fatal(err)
	}
	var transients []string
	for _, c := range tools.Calls {
		if where := setsLoaderPath(c); where != "" {
			t.Errorf("%s %s sets LD_LIBRARY_PATH in %s", c.Path, strings.Join(c.Args, " "), where)
		}
		if c.Path == "systemd-run" {
			unit := argOf(c.Args, "--unit")
			transients = append(transients, unit)
			if !unsetsLoaderPath(c) {
				t.Errorf("the transient %s does not unset LD_LIBRARY_PATH: %q", unit, c.Args)
			}
		}
	}
	// Both transients ran: VerifyDump's throwaway database and the
	// creation of the server's.
	if !slices.ContainsFunc(transients, func(u string) bool { return strings.HasPrefix(u, "backsight-verify-") }) ||
		!slices.Contains(transients, "backsight-db-init") {
		t.Errorf("transients %q, want VerifyDump's and backsight-db-init", transients)
	}
}
