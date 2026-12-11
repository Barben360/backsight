package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/telemetry"
)

// refusedSecret is a made-up secret, split so that no secret scanner reads
// it whole; no run of 4 of its characters is a word of the tests' texts.
const refusedSecret = "Zx9kLmQ2" + "wPq8Tz4Vb7Ny"

// leaksRun is the first run of 4 characters of secret found in text.
func leaksRun(text, secret string) string {
	for i := 0; i+4 <= len(secret); i++ {
		if strings.Contains(text, secret[i:i+4]) {
			return secret[i : i+4]
		}
	}
	return ""
}

// noRunUnder fails when a file under home (outbox, journal, telemetry,
// logs, session state, index) holds a run of 4 characters of secret.
func noRunUnder(t *testing.T, home, secret string) {
	t.Helper()
	files := 0
	err := filepath.WalkDir(home, func(path string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		if r := leaksRun(string(b), secret); r != "" {
			t.Errorf("%s holds %q of the secret", path, r)
		}
		return nil
	})
	if err != nil || files == 0 {
		t.Fatalf("walked %d files: %v", files, err)
	}
}

// secretStores is the detector kinds of each store event refused for a
// secret, joined, in order, as "<note kind>: <kinds>".
func secretStores(t *testing.T, home string) []string {
	t.Helper()
	var out []string
	for _, e := range eventsNamed(t, home, "store") {
		kinds, has := e["secret_kinds"].([]any)
		if secret := e["reason"] == telemetry.StoreReasonSecret; secret != has {
			t.Errorf("secret_kinds %v on a store %v for %v", e["secret_kinds"], e["result"], e["reason"])
		}
		if !has {
			continue
		}
		names := make([]string, 0, len(kinds))
		for _, k := range kinds {
			names = append(names, k.(string))
		}
		kind, _ := e["kind"].(string)
		out = append(out, kind+": "+strings.Join(names, ","))
	}
	return out
}

// A store refused for what looks like a secret names the kind and the line
// of the text as it was given, and says what to do; it never quotes the
// text. memory_store and backsight store answer alike, and the event
// records the kinds.
func TestAStoreRefusedForASecretNamesItsKindAndLine(t *testing.T) {
	cs := mcpSession(t)
	home := os.Getenv("HOME")
	pw := "DB_PASSWORD=" + refusedSecret
	key := "-----BEGIN " + "PRIVATE KEY-----\n" + refusedSecret + "\n" + refusedSecret + "\n-----END " + "PRIVATE KEY-----"
	cases := []struct{ name, text, where, kinds string }{
		{"first line", "Use " + pw + " for prod.", "(secret_value on line 1)", "secret_value"},
		{"third line", "Prod moved.\nIt has one host.\nUse " + pw + " for it.", "(secret_value on line 3)", "secret_value"},
		{"after blank lines", "\n\n  Use " + pw + " for prod.\n", "(secret_value on line 3)", "secret_value"},
		{"windows line ends", "Prod moved.\r\nUse " + pw + " for it.", "(secret_value on line 2)", "secret_value"},
		{"two lines, one kind", "Use " + pw + ".\nThen\n" + pw + ".", "(secret_value on lines 1 and 3)", "secret_value"},
		{"twice on a line", pw + " and " + pw, "(secret_value on line 1)", "secret_value"},
		{"after a key of four lines", "The key:\n" + key + "\nand\nuse " + pw + ".", "(private_key on line 2, secret_value on line 7)", "private_key,secret_value"},
		{"as many lines as named", strings.Repeat(pw+"\n", 5), "(secret_value on lines 1, 2, 3, 4 and 5)", "secret_value"},
		{"more lines than named", strings.Repeat(pw+"\n", 9), "(secret_value on lines 1, 2, 3, 4, 5 and others)", "secret_value"},
	}
	var want []string
	for _, c := range cases {
		recallQueries = nil
		before := retained.Load()
		code, _, all := storeJSON(t, "--kind", "convention", "--project", "billing", c.text)
		out, isErr := call(t, cs, "memory_store", map[string]any{"kind": "convention", "project": "billing", "text": c.text})
		if code != output.Usage || !isErr {
			t.Errorf("%s: exit %d, memory_store refused %v", c.name, code, isErr)
		}
		for surface, answer := range map[string]string{"backsight store": all, "memory_store": out} {
			for _, part := range []string{"nothing stored", "looks like a secret " + c.where, "Take the value out", "do not split, encode or reword it", "secrets never go to memory", "without writing it, then store the note again"} {
				if !strings.Contains(answer, part) {
					t.Errorf("%s, %s lacks %q:\n%s", c.name, surface, part, answer)
				}
			}
			if strings.Contains(answer, "holds a secret") {
				t.Errorf("%s, %s claims a secret:\n%s", c.name, surface, answer)
			}
			if r := leaksRun(answer, refusedSecret); r != "" {
				t.Errorf("%s, %s quotes %q of the text", c.name, surface, r)
			}
		}
		if retained.Load() != before || len(recallQueries) != 0 {
			t.Errorf("%s: %d sent, searched %q", c.name, retained.Load()-before, recallQueries)
		}
		want = append(want, "convention: "+c.kinds, "convention: "+c.kinds)
	}
	if got := secretStores(t, home); !slices.Equal(got, want) {
		t.Errorf("secret kinds recorded\n got %q\nwant %q", got, want)
	}
	noRunUnder(t, home, refusedSecret)
}

// What is checked is what would be stored: a value ending the text counts
// as one even when blanks follow it, which the note drops.
func TestAStoreChecksTheTextItWouldKeep(t *testing.T) {
	cs := mcpSession(t)
	for _, text := range []string{"The admin token: abcdefgh", "The admin token: abcdefgh  "} {
		out, isErr := call(t, cs, "memory_store", map[string]any{"kind": "convention", "project": "billing", "text": text})
		if !isErr || !strings.Contains(out, "(secret_value on line 1)") {
			t.Errorf("%q: %v %s", text, isErr, out)
		}
	}
}

// Only a refusal for a secret carries detector kinds: another refusal and
// a stored note carry none.
func TestOnlyASecretRefusalRecordsDetectorKinds(t *testing.T) {
	cs := mcpSession(t)
	home := os.Getenv("HOME")
	call(t, cs, "memory_store", map[string]any{"kind": "idea", "project": "billing", "text": "Keep 16."})
	if out, isErr := call(t, cs, "memory_store", map[string]any{"kind": "decision", "project": "billing", "text": "Keep 16."}); isErr {
		t.Fatal(out)
	}
	if got := secretStores(t, home); len(got) != 0 || len(eventsNamed(t, home, "store")) != 2 {
		t.Errorf("kinds %q over %d events", got, len(eventsNamed(t, home, "store")))
	}
}

// Each text a correction stores is checked, and the refusal names which
// one looks like a secret (the correction, the evidence, the replaced
// memory, or the correction completed with it), its kind and its line when
// the line is known, and what the agent can do: rewriting its correction
// helps only when the correction is at fault. Nothing is stored or
// retired, and the refused correction is counted with its kinds.
func TestARefusedCorrectionNamesTheTextItsKindAndLine(t *testing.T) {
	pw := "DB_PASSWORD=" + refusedSecret
	again := "without writing it, then call memory_credit again"
	for _, c := range []struct {
		name, correction, evidence, memory string
		want, not                          []string
	}{
		{"correction", "\nProd moved.\nUse " + pw + " for it.", "", "",
			[]string{"the correction has something that looks like a secret (secret_value on line 3)", "Take the value out", again}, nil},
		{"evidence", "", "the .env has " + pw, "",
			[]string{"the evidence has something that looks like a secret (secret_value on line 1)", "Take the value out", again}, nil},
		// stored on one line, so its lines are not those given: none is named
		{"evidence of several lines", "", "the .env has\n" + pw, "",
			[]string{"the evidence has something that looks like a secret (secret_value)", again}, []string{"line"}},
		{"replaced memory", "", "", `Prod moved.\nIt uses ` + pw + ` now.`,
			[]string{"the text of memory " + creditA + " has something that looks like a secret (secret_value on line 2)",
				"rewriting the correction changes nothing", "`backsight forget " + creditA + " --purge`", "`backsight forget " + creditA + "`", "memory_store"},
			[]string{"Take the value out", again}},
		{"completed correction", "Prod moved.\nIt now reads the DB password:", "", "",
			[]string{"the correction, completed with the text it replaces, has something that looks like a secret (secret_value on line 2)",
				"Reword the end of the correction", "`backsight forget " + creditA + "`"}, []string{"Take the value out", "--purge", "<id>"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			cs, home := creditSession(t)
			showIn(t, home, "S", creditA)
			rawFact(creditA)
			if c.memory != "" {
				memories[creditA] = `{"id":"` + creditA + `","text":"` + c.memory + `","type":"world","tags":["project:proj"]}`
			}
			args := verdict("wrong", "aaaaaaaa")
			if c.correction != "" {
				args["correction"] = c.correction
			}
			if c.evidence != "" {
				args["evidence"] = c.evidence
			}
			before := retained.Load()
			out, isErr := call(t, cs, "memory_credit", args)
			if !isErr || !strings.HasPrefix(out, "nothing stored: ") {
				t.Fatalf("%v %s", isErr, out)
			}
			for _, w := range c.want {
				if !strings.Contains(out, w) {
					t.Errorf("lacks %q:\n%s", w, out)
				}
			}
			for _, n := range c.not {
				if strings.Contains(out, n) {
					t.Errorf("has %q:\n%s", n, out)
				}
			}
			if r := leaksRun(out, refusedSecret); r != "" {
				t.Errorf("the answer quotes %q of the text", r)
			}
			if !nothingStored(t, home, before) || len(patches()) != 0 {
				t.Errorf("a refused correction stored or retired: patches %q", patches())
			}
			if got := secretStores(t, home); !slices.Equal(got, []string{"correction: secret_value"}) {
				t.Errorf("recorded %q", got)
			}
			if !creditEvent(t, home, `"verdict":"wrong"`, `"ok":false`) {
				t.Errorf("the refused credit is not recorded:\n%s", telemetryText(t, home))
			}
			noRunUnder(t, home, refusedSecret)
		})
	}
}
