package redact

import (
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Find names each hit's kind and its line in the text as given, whatever
// the rules before it replaced: a private key or a local secret over
// several lines takes its newlines with it.
func TestFindNamesKindAndOriginalLine(t *testing.T) {
	pass := "DB_PASSWORD=" + "Zx9kLmQ2" + "wPq8"
	pem := "-----BEGIN " + "PRIVATE KEY-----\n" + strings.Repeat("Ab3dE5gH9kLm", 4) + "\n-----END " + "PRIVATE KEY-----"
	SetLocalSecrets(func() []string { return []string{"local value one\nlocal value two"} })
	t.Cleanup(func() { SetLocalSecrets(nil) })
	for _, c := range []struct {
		name, in string
		want     []Hit
	}{
		{"nothing", "Billing keeps PostgreSQL 16.\nIt stays.", nil},
		{"first line", pass, []Hit{{"secret_value", 1}}},
		{"v2 token line", "a\n" + bst2Token, []Hit{{"backsight_token", 2}}},
		{"same line twice", "a\n" + pass + " " + pass, []Hit{{"secret_value", 2}, {"secret_value", 2}}},
		{"after a key", "a\n" + pem + "\nb\n" + pass, []Hit{{"private_key", 2}, {"secret_value", 6}}},
		{"after two keys", pem + "\n" + pem + "\n" + pass, []Hit{{"private_key", 1}, {"private_key", 4}, {"secret_value", 7}}},
		{"after a local secret of two lines", "local value one\nlocal value two\n" + pass, []Hit{{LocalKind, 1}, {"secret_value", 3}}},
		{"on the line a key ends", pem + " " + pass, []Hit{{"private_key", 1}, {"secret_value", 3}}},
		{"value on the line after its key", "password =\n" + "Zx9kLmQ2" + "wPq8", []Hit{{"secret_value", 2}}},
		{"inside what another rule marks", "a\nhttps://u:" + github + "@host/x", []Hit{{"github_token", 2}, {"url_password", 2}}},
		{"an escaped newline is no line", `a\n` + pass, []Hit{{"secret_value", 1}}},
		{"rules run in another order than the lines", pass + "\n" + github, []Hit{{"secret_value", 1}, {"github_token", 2}}},
	} {
		got, _ := Find(c.in)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// Over texts mixing plain lines and secrets of one or several lines, Find
// names exactly the line each starts on, and the kinds Text does.
func TestFindKeepsLinesOverRandomTexts(t *testing.T) {
	rng := rand.New(rand.NewPCG(451, 1)) //nolint:gosec // made-up texts, the same at each run
	pem := "-----BEGIN " + "PRIVATE KEY-----\n" + strings.Repeat("Ab3dE5gH9kLm\n", 5) + "-----END " + "PRIVATE KEY-----"
	blocks := []struct{ kind, text string }{
		{"", "Billing keeps PostgreSQL 16."}, {"", ""}, {"", "Two lines\nof prose."},
		{"private_key", pem}, {"github_token", "use " + github + " here"}, {"aws_access_key", aws + " too"},
		{"secret_value", "DB_PASSWORD=" + "Zx9kLmQ2" + "wPq8 for prod"},
	}
	for range 500 {
		var text []string
		var want []Hit
		line := 1
		for range 1 + rng.IntN(12) {
			b := blocks[rng.IntN(len(blocks))]
			if b.kind != "" {
				want = append(want, Hit{b.kind, line})
			}
			text = append(text, b.text)
			line += 1 + strings.Count(b.text, "\n")
		}
		in := strings.Join(text, "\n")
		got, kinds := Find(in)
		if !slices.Equal(got, want) {
			t.Fatalf("%q:\n got %v\nwant %v", in, got, want)
		}
		if _, same := Text(in); !slices.Equal(kinds, same) {
			t.Fatalf("%q: Find's kinds %v, Text's %v", in, kinds, same)
		}
	}
}

// Kinds is every rule's kind, each once, sorted, and nothing but a name:
// a refusal and the telemetry show it.
func TestKindsIsTheClosedSetOfNames(t *testing.T) {
	kinds := Kinds()
	if !slices.IsSorted(kinds) || len(slices.Compact(slices.Clone(kinds))) != len(kinds) {
		t.Errorf("not sorted and unique: %v", kinds)
	}
	for _, want := range []string{LocalKind, "high_entropy", "secret_value", "private_key", "github_token", "aws_secret_key"} {
		if !slices.Contains(kinds, want) {
			t.Errorf("no %s", want)
		}
	}
	for _, r := range rules {
		if !slices.Contains(kinds, r.kind) {
			t.Errorf("rule %s is missing", r.kind)
		}
	}
	for _, k := range kinds {
		if !regexp.MustCompile(`^[a-z0-9_]{3,32}$`).MatchString(k) {
			t.Errorf("%q is not a plain name", k)
		}
	}
}
