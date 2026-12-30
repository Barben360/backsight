package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// Every backsight command doctor's checks name (a fix, a summary) exists:
// the reattribution check once advised `jobs status`, which never did.
//
// The --vibe flag of client install is named ahead of its build: the Vibe
// checks' fixes say it, and the flag lands with the setup wiring (issue
// #511). It is accepted only while missing, and the test below asks for
// the entry to be removed once built, as docsPending does for commands.
func init() {
	pendingFlags["client install"] = []string{"vibe"}
}

// A pending flag that is built now must leave the list.
func TestDoctorPendingFlagsAreMissing(t *testing.T) {
	root := docsRoot()
	for path, flags := range pendingFlags {
		cmd, _, err := root.Find(strings.Fields(path))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range flags {
			if cmd.Flag(f) != nil {
				t.Errorf("backsight %s --%s is built now: remove it from pendingFlags", path, f)
			}
		}
	}
}
func TestDoctorNamesOnlyExistingCommands(t *testing.T) {
	root := docsRoot()
	files, err := filepath.Glob("../doctor/*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, f, raw, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range doctorCommands(root, text) {
				found++
				if err := checkMention(root, m, nil); err != nil {
					t.Errorf("%s: `backsight %s`: %v", fset.Position(lit.Pos()), strings.Join(m, " "), err)
				}
			}
			return true
		})
	}
	if found < 20 {
		t.Errorf("only %d backsight command(s) found in doctor's texts; the scan reads nothing?", found)
	}
}

// A command that does not exist is seen at any depth, and a sentence about
// backsight is no command.
func TestDoctorCommandsFindsWhatIsNamed(t *testing.T) {
	root := docsRoot()
	for text, want := range map[string]string{
		"backsight repair now; backsight doctor": "repair now;|doctor",
		"stop it, then backsight repair":         "repair",
		"backsight jobs status; more":            "jobs status;",
		"see it (backsight jobs tick)":           "jobs tick)",
		"a hook backsight wrote is gone":         "",
		"backsight is not set up yet":            "",
	} {
		var got []string
		for _, m := range doctorCommands(root, text) {
			got = append(got, strings.Join(m, " "))
		}
		if strings.Join(got, "|") != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

// doctorCommands returns the commands a text names, each up to the first
// word that ends a clause or goes on with the sentence. Unlike the docs,
// doctor's texts mark no code, and say backsight as a name too: what follows
// it is a command when it starts with a real one, or when backsight stands
// where a text gives a command to run.
func doctorCommands(root *cobra.Command, text string) [][]string {
	var out [][]string
	parts := strings.Split(text, "backsight ")
	for i, part := range parts[1:] {
		before := parts[i]
		given := i == 0 && before == "" || strings.HasSuffix(before, "; ") || strings.HasSuffix(before, "then ") || strings.HasSuffix(before, "run ")
		var args []string
		for _, w := range strings.Fields(part) {
			if w == "and" || w == "prevents" || strings.HasPrefix(w, "(") { // the sentence goes on
				break
			}
			args = append(args, w)
			if strings.ContainsAny(w[len(w)-1:], ";,.:)") {
				break
			}
		}
		if len(args) > 0 && slices.Contains([]string{"is", "never", "rebuilds"}, args[0]) { // backsight as the subject
			continue
		}
		if len(args) > 0 && (given || findSub(root, trimWord(args[0])) != nil) {
			out = append(out, args)
		}
	}
	return out
}
