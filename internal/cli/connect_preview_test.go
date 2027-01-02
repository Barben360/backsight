package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/token"
)

// previewHost is joinableHost extracting with Mistral 5 Flash: its token
// carries the consent a client must accept.
func previewHost(t *testing.T) token.Token {
	t.Helper()
	tok := joinableHost(t)
	tok.LLM = token.LLM{Provider: "openai", Model: "mistral-5-flash", Currency: "USD", PriceInput: 0.21, PriceCached: 0.025, PriceOutput: 0.60}
	tok.Consent = &token.ConsentMetadata{ConsentEpoch: strings.Repeat("0123abcd", 4), TermsVersion: consentpkg.PreviewTermsVersion,
		Kind: consentpkg.PreviewKind, NoticeURL: consentpkg.PreviewNoticeURL}
	return tok
}

// joinPreview runs connect with tok, consent given, plus extra arguments.
func joinPreview(t *testing.T, tok token.Token, extra ...string) (int, connectEnvelope, string) {
	t.Helper()
	args := append([]string{"connect", "--token-file", tokenFile(t, tok), "--answer", "consent=yes", "--non-interactive", "--json"}, extra...)
	code, out, errOut := run(t, args...)
	if leaked(out+errOut, tok) {
		t.Errorf("the token or its key was printed")
	}
	return code, parseConnect(t, out), out + errOut
}

func asksPreview(t *testing.T, env connectEnvelope) bool {
	t.Helper()
	if env.Error == nil {
		return false
	}
	raw, _ := json.Marshal(env.Error.Questions)
	var qs []setup.Question
	return json.Unmarshal(raw, &qs) == nil && len(qs) == 1 && qs[0].ID == "ack_preview" && strings.Contains(qs[0].Prompt, "server's host")
}

// The host extracts this PC's sessions on Public Preview terms: they are
// asked before config, key, cursors or binding change, and nothing is sent.
func TestConnectAsksThePreviewAckBeforeTheSwitch(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     []string
		code     int
		declined bool
	}{
		{"not answered", nil, output.NeedsUser, false},
		{"ack_preview=no", []string{"--answer", "ack_preview=no"}, output.OK, true},
		{"consent=no", []string{"--answer", "consent=no", "--answer", "ack_preview=yes"}, output.OK, true},
		{"another answer", []string{"--answer", "ack_preview=maybe"}, output.Usage, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, f := setupMachine(t)
			tok := previewHost(t)
			switchingClient(t, home)
			writeTranscript(t, home, "waiting", time.Now().Add(-2*time.Hour))
			before, sent := treeOf(t, home), retained.Load()
			code, env, text := joinPreview(t, tok, tc.args...)
			if code != tc.code || env.Data.Declined != tc.declined {
				t.Fatalf("exit %d, declined %v\n%s", code, env.Data.Declined, text)
			}
			if tc.args == nil && (!asksPreview(t, env) || !strings.HasSuffix(env.Error.Resume, " --answer consent=yes --answer ack_preview=yes")) {
				t.Errorf("question or resume missing: %+v", env.Error)
			}
			sameTree(t, before, treeOf(t, home))
			if retained.Load() != sent || len(f.calls) != 0 {
				t.Errorf("%d item(s) sent, steps %v", retained.Load()-sent, f.commands())
			}
		})
	}
}

func TestConnectPlanListsThePreviewAck(t *testing.T) {
	home := isolate(t)
	tok := previewHost(t)
	before := treeOf(t, home)
	code, out, errOut := run(t, "connect", "--token-file", tokenFile(t, tok), "--plan", "--json")
	env := parseConnect(t, out)
	if code != output.OK || len(env.Data.Questions) != 1 || env.Data.Questions[0].ID != "ack_preview" || !hasConnectStep(env.Data.Steps, "ack_preview", "planned", "training") {
		t.Errorf("exit %d\n%s%s", code, out, errOut)
	}
	sameTree(t, before, treeOf(t, home))
}

// Accepted, the exact scope is recorded under the server's id, setup does
// not ask again, sessions go out, and past ones still need their own yes.
func TestConnectWithThePreviewAck(t *testing.T) {
	home, _ := setupMachine(t)
	tok := previewHost(t)
	d := pathsOf(home)
	code, env, text := joinPreview(t, tok, "--answer", "ack_preview=yes")
	if code != output.OK || env.Data.Setup == nil {
		t.Fatalf("exit %d\n%s", code, text)
	}
	for _, q := range env.Data.Setup.Questions {
		if q.ID == "ack_preview" && (q.Asked() || q.Value != "yes") {
			t.Errorf("setup asks the acknowledgment again: %+v", q)
		}
	}
	rec, err := setup.Load(d.SetupFile())
	if err != nil || rec == nil {
		t.Fatalf("setup record: %v", err)
	}
	got, want := rec.PreviewConsents[tok.ServerID], consentpkg.Record{ServerID: tok.ServerID, Provider: "openai", Model: "mistral-5-flash",
		TermsVersion: tok.Consent.TermsVersion, Kind: tok.Consent.Kind, NoticeURL: tok.Consent.NoticeURL, ConsentEpoch: tok.Consent.ConsentEpoch, Acknowledged: true}
	if got != want || len(rec.PreviewConsents) != 1 {
		t.Errorf("recorded %+v, want %+v (of %d)", got, want, len(rec.PreviewConsents))
	}
	if st, _ := state.Load(d.StateFile()); st.Consent != nil {
		t.Errorf("a client holds no host consent: %+v", st.Consent)
	}

	idleSessionSinceJoin(t, home, "live")
	before := retained.Load()
	if code, out, errOut := run(t, "retain", "flush"); code != output.OK || retained.Load() != before+1 {
		t.Errorf("an ordinary send: exit %d, %d sent\n%s%s", code, retained.Load()-before, out, errOut)
	}
	if code, _, errOut := run(t, "retain", "backfill"); code != output.NeedsUser || !strings.Contains(errOut, "--allow-preview") {
		t.Errorf("a backfill without its flag: exit %d, %s", code, errOut)
	}
	if code, out, errOut := run(t, "retain", "backfill", "--allow-preview"); code != output.OK {
		t.Errorf("a backfill with its flag: exit %d\n%s%s", code, out, errOut)
	}
	// Setup again on this client has nothing to ask.
	if code, out, errOut := run(t, "setup", "--answer", "consent=yes", "--non-interactive", "--json"); code != output.OK {
		t.Errorf("setup again: exit %d\n%s%s", code, out, errOut)
	}
	if rec, _ := setup.Load(d.SetupFile()); rec.PreviewConsents[tok.ServerID] != want {
		t.Errorf("setup changed the record: %+v", rec.PreviewConsents)
	}
}

// The same epoch is not asked twice; another epoch, model or terms version
// is, and so is another server, whose record leaves the first one alone.
func TestConnectAsksThePreviewAckAgainOnlyForAnotherScope(t *testing.T) {
	home, _ := setupMachine(t)
	tok := previewHost(t)
	if code, _, text := joinPreview(t, tok, "--answer", "ack_preview=yes"); code != output.OK {
		t.Fatalf("first connect: exit %d\n%s", code, text)
	}
	if code, env, text := joinPreview(t, tok); code != output.OK || env.Data.Situation != joinSame {
		t.Errorf("the same scope: exit %d\n%s", code, text)
	}
	for name, edit := range map[string]func(*token.Token){
		"epoch":  func(tk *token.Token) { tk.Consent.ConsentEpoch = strings.Repeat("f", 32) },
		"model":  func(tk *token.Token) { tk.LLM.Model = "mistral-5-nano" },
		"terms":  func(tk *token.Token) { tk.Consent.TermsVersion = "2027-06-01" },
		"notice": func(tk *token.Token) { tk.Consent.NoticeURL = "https://legal.mistral.ai/terms/preview/" },
	} {
		next, consent := tok, *tok.Consent
		next.Consent = &consent
		edit(&next)
		before := treeOf(t, home)
		code, env, text := joinPreview(t, next)
		if code != output.NeedsUser || !asksPreview(t, env) {
			t.Errorf("another %s: exit %d\n%s", name, code, text)
		}
		if raw, _ := json.Marshal(env.Error); name == "notice" && !strings.Contains(string(raw), next.Consent.NoticeURL) || name == "terms" && !strings.Contains(string(raw), "2027-06-01") {
			t.Errorf("another %s: the question does not show the host's: %s", name, raw)
		}
		sameTree(t, before, treeOf(t, home))
	}
	// New terms accepted: this PC sends under them, and is not asked again.
	next, consent := tok, *tok.Consent
	consent.TermsVersion, consent.ConsentEpoch = "2027-06-01", strings.Repeat("e", 32)
	next.Consent = &consent
	if code, _, text := joinPreview(t, next, "--answer", "ack_preview=yes"); code != output.OK {
		t.Fatalf("new terms accepted: exit %d\n%s", code, text)
	}
	if code, _, text := joinPreview(t, next); code != output.OK {
		t.Errorf("new terms asked twice: exit %d\n%s", code, text)
	}
	idleSessionSinceJoin(t, home, "live")
	before := retained.Load()
	if code, out, errOut := run(t, "retain", "flush"); code != output.OK || retained.Load() != before+1 {
		t.Errorf("a send under the host's newer terms: exit %d, %d sent\n%s%s", code, retained.Load()-before, out, errOut)
	}

	first, _ := setup.Load(pathsOf(home).SetupFile())
	other := previewHost(t)
	if other.ServerID == tok.ServerID {
		t.Fatal("the second fake server has the first one's id")
	}
	if code, env, text := joinPreview(t, other); code != output.NeedsUser || !asksPreview(t, env) {
		t.Errorf("another server: exit %d\n%s", code, text)
	}
	if code, _, text := joinPreview(t, other, "--answer", "ack_preview=yes"); code != output.OK {
		t.Fatalf("another server accepted: exit %d\n%s", code, text)
	}
	rec, _ := setup.Load(pathsOf(home).SetupFile())
	if rec.PreviewConsents[tok.ServerID] != first.PreviewConsents[tok.ServerID] || !rec.PreviewConsents[other.ServerID].Acknowledged {
		t.Errorf("records: %+v", rec.PreviewConsents)
	}
}

// A connect that rolls back leaves no acknowledgment behind, and one whose
// record cannot be written sends nothing until connect is run again.
func TestConnectRollsBackWithoutAPreviewRecord(t *testing.T) {
	for _, step := range []string{"config", "secrets"} {
		home, _ := setupMachine(t)
		tok := previewHost(t)
		switchingClient(t, home)
		gen := sendsGeneration(pathsOf(home))
		before := treeOf(t, home)
		withConnectFault(t, step)
		if code, _, text := joinPreview(t, tok, "--answer", "ack_preview=yes"); code != output.RolledBack {
			t.Errorf("%s: exit %d\n%s", step, code, text)
		}
		sameTreeButGeneration(t, home, before, gen)
	}
}

// Without its exact record, a client of a Preview host sends nothing and
// starts no bulk work, and says how to go on.
func TestPreviewClientWithoutItsRecordSendsNothing(t *testing.T) {
	home, _ := setupMachine(t)
	tok := previewHost(t)
	d := pathsOf(home)
	if code, _, text := joinPreview(t, tok, "--answer", "ack_preview=yes"); code != output.OK {
		t.Fatalf("connect: exit %d\n%s", code, text)
	}
	rec, _ := setup.Load(d.SetupFile())
	rec.PreviewConsents = nil
	delete(rec.Answers, "ack_preview")
	if err := rec.Save(d.SetupFile()); err != nil {
		t.Fatal(err)
	}
	idleSessionSinceJoin(t, home, "live")
	before := retained.Load()
	for _, args := range [][]string{
		{"retain", "flush"},
		{"retain", "backfill", "--allow-preview"},
		{"setup", "--answer", "ack_preview=yes", "--answer", "consent=yes", "--non-interactive"},
	} {
		code, out, errOut := run(t, args...)
		if code == output.OK || !strings.Contains(out+errOut, "backsight connect") {
			t.Errorf("%v: exit %d\n%s%s", args, code, out, errOut)
		}
	}
	if retained.Load() != before {
		t.Errorf("%d item(s) sent without an acknowledgment", retained.Load()-before)
	}
}

// This PC's own Preview server, left behind by a connect, holds nothing of
// what goes to an ordinary host.
func TestOrdinaryClientIgnoresItsOwnDormantPreviewServer(t *testing.T) {
	home, _ := setupMachine(t)
	tok := joinableHost(t)
	d := pathsOf(home)
	if code, _, text := joinPreview(t, tok); code != output.OK {
		t.Fatalf("connect: exit %d\n%s", code, text)
	}
	if err := state.Update(d, "test", func(st *state.State) error {
		st.ConsentHostID = "own-host"
		st.Consent = &consentpkg.Record{HostID: "own-host", Provider: "openai", Model: "mistral-5-flash", ConsentEpoch: "own-epoch", Acknowledged: true}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	idleSessionSinceJoin(t, home, "live")
	before := retained.Load()
	if code, out, errOut := run(t, "retain", "flush"); code != output.OK || retained.Load() != before+1 {
		t.Errorf("exit %d, %d sent\n%s%s", code, retained.Load()-before, out, errOut)
	}
}

// Tokens whose consent this version cannot ask for are refused before the
// server is called.
func TestConnectRefusesAPreviewTokenItCannotAskFor(t *testing.T) {
	for name, edit := range map[string]func(*token.Token){
		"a Mistral 5 model without consent": func(tk *token.Token) { tk.Consent = nil },
		"another kind of consent":           func(tk *token.Token) { tk.Consent.Kind = "something-newer" },
		"a model this version does not know": func(tk *token.Token) {
			tk.LLM.Model = "mistral-9-flash"
		},
	} {
		home := isolate(t)
		tok := previewHost(t)
		edit(&tok)
		before := treeOf(t, home)
		code, env, text := joinPreview(t, tok, "--answer", "ack_preview=yes")
		if code != output.Blocked || env.Error == nil || !strings.Contains(env.Error.Message, "update") {
			t.Errorf("%s: exit %d\n%s", name, code, text)
		}
		if len(bankCalls) != 0 {
			t.Errorf("%s: the server was called: %v", name, bankCalls)
		}
		sameTree(t, before, treeOf(t, home))
	}
}

// A key rotation left unfinished here is recovered first: connect would
// write its key over the journal's.
func TestConnectRefusesDuringAPendingRotation(t *testing.T) {
	home, _ := setupMachine(t)
	tok := joinableHost(t)
	d := pathsOf(home)
	sec := pendingTestSecrets()
	if err := config.UpdateSecrets(d.SecretsFile(), func(s *config.Secrets) error { *s = sec; return nil }); err != nil {
		t.Fatal(err)
	}
	before := treeOf(t, home)
	code, env, text := joinPreview(t, tok)
	if code == output.OK || env.Error == nil || !strings.Contains(env.Error.Message+env.Error.Resume, consentRecoveryCommand) {
		t.Errorf("exit %d\n%s", code, text)
	}
	sameTree(t, before, treeOf(t, home))
}

// The new host's provider is named, not the one of the endpoint this PC's
// own server used: a client's config keeps no base URL of its own.
func TestConnectDropsTheOwnServersBaseURL(t *testing.T) {
	home, _ := setupMachine(t)
	tok := joinableHost(t)
	tok.LLM.Provider, tok.LLM.Model = "openai", "gpt-6-luna"
	d := pathsOf(home)
	asClientOf(t, home, "http://100.101.1.2:8888")
	raw := mustRead(t, d.ConfigFile()) + "\n[llm]\nprovider = \"openai\"\nmodel = \"mistral-small-2603\"\nbase_url = \"https://api.mistral.ai/v1\"\n"
	if err := os.WriteFile(d.ConfigFile(), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, text := joinPreview(t, tok); code != output.OK {
		t.Fatalf("exit %d\n%s", code, text)
	}
	cfg, err := config.Load(d.ConfigFile(), d, home)
	if err != nil || cfg.LLM.BaseURL != "" || cfg.LLM.DisplayProvider() != "openai" {
		t.Errorf("base URL %q, shown as %s, %v", cfg.LLM.BaseURL, cfg.LLM.DisplayProvider(), err)
	}
}

// The host switches to Preview and rotates: this PC's old key is refused,
// its session waits, and the new token, once accepted, delivers it once.
func TestPreviewRotationHoldsAnOldClientUntilItReconnects(t *testing.T) {
	home, _ := setupMachine(t)
	tok := joinableHost(t)
	if code, _, text := joinPreview(t, tok); code != output.OK {
		t.Fatalf("connect: exit %d\n%s", code, text)
	}
	d := pathsOf(home)
	idleSessionSinceJoin(t, home, "held")
	next := tok
	next.APIKey = strings.Repeat("rotated-", 4)
	next.LLM = token.LLM{Provider: "openai", Model: "mistral-5-flash", Currency: "USD", PriceInput: 0.21, PriceOutput: 0.60}
	next.Consent = &token.ConsentMetadata{ConsentEpoch: strings.Repeat("9", 32), TermsVersion: consentpkg.PreviewTermsVersion, Kind: consentpkg.PreviewKind, NoticeURL: consentpkg.PreviewNoticeURL}
	acceptedKey.Store(next.APIKey)
	before, cursors := retained.Load(), treeOf(t, d.CursorsDir())
	if code, out, errOut := run(t, "retain", "flush"); code == output.OK || retained.Load() != before {
		t.Errorf("the old key: exit %d, %d sent\n%s%s", code, retained.Load()-before, out, errOut)
	}
	sameTree(t, cursors, treeOf(t, d.CursorsDir()))
	if code, env, text := joinPreview(t, next); code != output.NeedsUser || !asksPreview(t, env) {
		t.Errorf("the new token without an acknowledgment: exit %d\n%s", code, text)
	}
	code, env, text := joinPreview(t, next, "--answer", "ack_preview=yes")
	if code != output.OK || env.Data.Situation != joinSame {
		t.Fatalf("reconnect: exit %d, %s\n%s", code, env.Data.Situation, text)
	}
	for i := 0; i < 2; i++ {
		if code, out, errOut := run(t, "retain", "flush"); code != output.OK {
			t.Errorf("flush %d: exit %d\n%s%s", i, code, out, errOut)
		}
	}
	if got := retained.Load() - before; got != 1 {
		t.Errorf("the held session was delivered %d time(s)", got)
	}
}

// idleSessionSinceJoin is a session of this PC written after it joined, now idle.
func idleSessionSinceJoin(t *testing.T, home, id string) {
	t.Helper()
	joined := time.Now()
	if err := state.Update(pathsOf(home), "test", func(s *state.State) error { s.RetainSince = &joined; return nil }); err != nil {
		t.Fatal(err)
	}
	writeTranscript(t, home, id, joined.Add(time.Hour))
	withClock(t, joined.Add(3*time.Hour))
}

// Notes wait as sessions do on a client without its acknowledgment, stored
// by hand or by the tick, and go out once it is there.
func TestPreviewClientWithoutItsRecordKeepsItsNotes(t *testing.T) {
	home, _ := setupMachine(t)
	tok := previewHost(t)
	d := pathsOf(home)
	if code, _, text := joinPreview(t, tok, "--answer", "ack_preview=yes"); code != output.OK {
		t.Fatalf("connect: exit %d\n%s", code, text)
	}
	rec, err := setup.Load(d.SetupFile())
	if err != nil || rec == nil {
		t.Fatal(err)
	}
	accepted := rec.PreviewConsents
	rec.PreviewConsents = nil
	if err := rec.Save(d.SetupFile()); err != nil {
		t.Fatal(err)
	}
	before := retained.Load()
	code, out, errOut := run(t, "store", "--json", "--kind", "decision", "--project", "p", "the invoices keep their numbering, decided today for good")
	if code != output.OK || retained.Load() != before || !strings.Contains(out, `"queued"`) || !strings.Contains(out, "backsight connect") {
		t.Errorf("store: exit %d, %d sent\n%s%s", code, retained.Load()-before, out, errOut)
	}
	if run(t, "jobs", "tick"); retained.Load() != before {
		t.Errorf("the tick sent %d note(s) without an acknowledgment", retained.Load()-before)
	}
	rec, _ = setup.Load(d.SetupFile())
	rec.PreviewConsents = accepted
	if err := rec.Save(d.SetupFile()); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := run(t, "jobs", "tick"); retained.Load() != before+1 {
		t.Errorf("acknowledged: exit %d, %d sent, want the note once\n%s%s", code, retained.Load()-before, out, errOut)
	}
}

// A note stored while the server's key is changing waits for the end of it.
func TestPendingRotationKeepsNotes(t *testing.T) {
	home, _, _ := tokenHost(t)
	d := pathsOf(home)
	if err := config.UpdateSecrets(d.SecretsFile(), func(s *config.Secrets) error {
		s.PendingConsentRotation = &consentpkg.PendingRotation{ID: "r", Phase: consentpkg.PhaseStarted, PreviousAPIKey: "previous-key-previous-key"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := retained.Load()
	code, out, errOut := run(t, "store", "--json", "--kind", "decision", "--project", "p", "the invoices keep their numbering, decided today for good")
	if code != output.OK || retained.Load() != before || !strings.Contains(out, "backsight server start") || strings.Contains(out+errOut, "previous-key") {
		t.Errorf("store: exit %d, %d sent\n%s%s", code, retained.Load()-before, out, errOut)
	}
}
