package setup

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/paths"
)

func find(t *testing.T, qs []Question, id string) Question {
	t.Helper()
	for _, q := range qs {
		if q.ID == id {
			return q
		}
	}
	t.Fatalf("no question %q in %v", id, ids(qs))
	return Question{}
}

func ids(qs []Question) []string {
	var out []string
	for _, q := range qs {
		out = append(out, q.ID)
	}
	return out
}

func has(qs []Question, id string) bool {
	for _, q := range qs {
		if q.ID == id {
			return true
		}
	}
	return false
}

func TestFreshInstallAsksEverythingWithRecommendations(t *testing.T) {
	qs, extra, err := Resolve(Inputs{Backfill: func(string, bool, bool, bool) Backlog { return claudeBacklog(12, "≈ $0.40") }})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"provider", "model", "retention", "backups", "briefing_refresh", "backfill", "consent"}
	if got := strings.Join(ids(qs), ","); got != strings.Join(want, ",") {
		t.Fatalf("questions %s, want %s", got, strings.Join(want, ","))
	}
	for _, q := range qs {
		if !q.Asked() {
			t.Errorf("%s resolved without an answer: %+v", q.ID, q)
		}
	}
	if p := find(t, qs, "provider"); p.Recommended != "deepseek" || !p.Required {
		t.Errorf("provider: %+v", p)
	}
	if m := find(t, qs, "model"); m.Default != "deepseek-flash" {
		t.Errorf("model default %q", m.Default)
	}
	if b := find(t, qs, "backfill"); b.Options[0].Cost != "≈ $0.40" || !strings.Contains(b.Prompt, "12") {
		t.Errorf("backfill question lacks its plan: %+v", b)
	}
	if extra["api_port"] != "8888" || extra["ui_port"] != "9999" {
		t.Errorf("hidden defaults: %v", extra)
	}
}

func TestNonInteractiveDefaultsLeaveRequiredQuestionsOpen(t *testing.T) {
	qs, _, err := Resolve(Inputs{})
	if err != nil {
		t.Fatal(err)
	}
	missing := Defaults(qs)
	if strings.Join(missing, ",") != "provider,consent" {
		t.Fatalf("missing %v, want provider and consent", missing)
	}
	if r := find(t, qs, "retention"); r.Value != "3650" || r.Source != "default" {
		t.Errorf("retention not defaulted: %+v", r)
	}
}

func TestProviderShapesTheFollowUpQuestions(t *testing.T) {
	cases := []struct {
		provider        string
		model           string
		baseURL, ack    bool
		backfillDefault string
	}{
		{"deepseek", "deepseek-flash", false, false, "yes"},
		{"ollama", "qwen3:8b", true, false, "yes"},
		{"anthropic", "claude-haiku-5-5", true, false, "yes"},
		{"claude-code", "claude-haiku-5-5", false, true, "no"},
	}
	for _, c := range cases {
		qs, _, err := Resolve(Inputs{Answers: map[string]string{"provider": c.provider}, Backfill: func(string, bool, bool, bool) Backlog { return claudeBacklog(3, "") }})
		if err != nil {
			t.Fatalf("%s: %v", c.provider, err)
		}
		if has(qs, "base_url") != c.baseURL || has(qs, "ack_subscription") != c.ack {
			t.Errorf("%s: questions %v", c.provider, ids(qs))
		}
		if m := find(t, qs, "model"); m.Default != c.model {
			t.Errorf("%s: model default %q, want %q", c.provider, m.Default, c.model)
		}
		if b := find(t, qs, "backfill"); b.Default != c.backfillDefault {
			t.Errorf("%s: backfill default %q", c.provider, b.Default)
		}
	}
	qs, _, _ := Resolve(Inputs{Answers: map[string]string{"provider": "ollama"}})
	if b := find(t, qs, "base_url"); b.Default != "http://host.docker.internal:11434" {
		t.Errorf("ollama base URL default %q", b.Default)
	}
	// On Linux Ollama listens on 127.0.0.1, out of the container's reach:
	// the question says so and where the fix is.
	if b := find(t, qs, "base_url"); !strings.Contains(b.Prompt, "OLLAMA_HOST") || !strings.Contains(b.Prompt, "backsight guide install#local-models-with-ollama") {
		t.Errorf("ollama base URL prompt %q does not say how to make Ollama reachable", b.Prompt)
	}
}

func TestUnlistedProviderNeedsAModel(t *testing.T) { // see also TestNonInteractiveAnthropicNeedsNoBaseURL
	qs, _, err := Resolve(Inputs{Answers: map[string]string{"provider": "groq"}})
	if err != nil {
		t.Fatal(err)
	}
	if missing := Defaults(qs); !strings.Contains(strings.Join(missing, ","), "model") {
		t.Errorf("an unlisted provider must not get a default model: missing %v", missing)
	}
}

func TestBackfillPlanFollowsTheChosenModel(t *testing.T) {
	var asked string
	_, _, err := Resolve(Inputs{Answers: map[string]string{"provider": "anthropic"}, Backfill: func(m string, _, _, _ bool) Backlog { asked = m; return claudeBacklog(1, "") }})
	if err != nil || asked != "claude-haiku-5-5" {
		t.Errorf("backfill estimated for %q (%v), want the anthropic preset", asked, err)
	}
	_, _, _ = Resolve(Inputs{Answers: map[string]string{"provider": "anthropic", "model": "claude-sonnet-5-5"}, Backfill: func(m string, _, _, _ bool) Backlog { asked = m; return claudeBacklog(1, "") }})
	if asked != "claude-sonnet-5-5" {
		t.Errorf("backfill estimated for %q, want the answered model", asked)
	}
}

func TestNoBackfillOrReferenceQuestionWithoutCause(t *testing.T) {
	qs, _, _ := Resolve(Inputs{Backfill: func(string, bool, bool, bool) Backlog { return claudeBacklog(0, "") }})
	if has(qs, "backfill") || has(qs, "reference") {
		t.Errorf("questions %v", ids(qs))
	}
	qs, _, _ = Resolve(Inputs{ReferencePieces: 4})
	if r := find(t, qs, "reference"); r.Default != "retire" || !strings.Contains(r.Prompt, "4 pieces") {
		t.Errorf("reference: %+v", r)
	}
}

func TestInvalidAnswersAreUsageErrors(t *testing.T) {
	for _, a := range []map[string]string{
		{"colour": "blue"},
		{"backups": "maybe"},
		{"retention": "0"},
		{"retention": "forever"},
		{"consent": "sure"},
		{"api_port": "70000"},
		{"api_port": "9999"}, // equals the ui port
		{"project": "Backsight"},
		{"project": "../x"},
		{"scheduler": "sometimes"},
		{"provider": "claude-code", "ack_subscription": "no"},
	} {
		_, _, err := Resolve(Inputs{Answers: a})
		var ue *UsageError
		if !errors.As(err, &ue) {
			t.Errorf("%v accepted (%v)", a, err)
		}
	}
	if _, _, err := Resolve(Inputs{Answers: map[string]string{"retention": "90", "provider": "my-gateway", "model": "m"}}); err != nil {
		t.Errorf("free-text answers refused: %v", err)
	}
}

func TestAnswersBeatSavedAnswersBeatDefaults(t *testing.T) {
	qs, extra, err := Resolve(Inputs{Answers: map[string]string{"backups": "off", "ui_port": "9998"}, Saved: map[string]string{"backups": "on", "provider": "openai", "ui_port": "9000"}})
	if err != nil {
		t.Fatal(err)
	}
	if b := find(t, qs, "backups"); b.Value != "off" || b.Source != "answer" {
		t.Errorf("backups %+v", b)
	}
	if p := find(t, qs, "provider"); p.Value != "openai" || p.Source != "saved" {
		t.Errorf("provider %+v", p)
	}
	if extra["ui_port"] != "9998" {
		t.Errorf("ui_port %q", extra["ui_port"])
	}
}

func adopted(t *testing.T) *config.Config {
	t.Helper()
	cfg := config.Default(paths.Dirs{Data: "/d"}, "/home/u")
	cfg.Server.URL, cfg.Server.UIPort = "http://127.0.0.1:18888", 19999
	cfg.LLM.Provider, cfg.LLM.Model = "deepseek", "deepseek-v4-flash"
	cfg.Clients.ClaudeCode.RetentionDays = 3650
	return &cfg
}

func TestAnExistingConfigAnswersAndRefusesContradictions(t *testing.T) {
	cfg := adopted(t)
	qs, extra, err := Resolve(Inputs{Config: cfg, Answers: map[string]string{"provider": "deepseek"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"provider", "model", "retention", "backups"} {
		if q := find(t, qs, id); q.Source != "config" || q.Asked() {
			t.Errorf("%s not taken from the config: %+v", id, q)
		}
	}
	if extra["api_port"] != "18888" || extra["ui_port"] != "19999" {
		t.Errorf("ports %v, want the config's", extra)
	}
	if !find(t, qs, "consent").Asked() {
		t.Error("consent must still be asked when adopting")
	}
	for _, a := range []map[string]string{{"provider": "openai"}, {"api_port": "8888"}, {"backups": "off"}} {
		_, _, err := Resolve(Inputs{Config: cfg, Answers: a})
		var ue *UsageError
		if !errors.As(err, &ue) || !strings.Contains(ue.Msg, "config.toml") {
			t.Errorf("%v contradicts the config but got %v", a, err)
		}
	}
	cfg.Clients.ClaudeCode.RetentionDays = 0 // not managed yet: still a question
	qs, _, _ = Resolve(Inputs{Config: cfg})
	if !find(t, qs, "retention").Asked() {
		t.Error("retention_days = 0 must leave the retention question open")
	}
}

func TestQuestionJSONCarriesAsked(t *testing.T) {
	b, _ := json.Marshal(Question{ID: "x", Value: "v", Source: "answer"})
	if !strings.Contains(string(b), `"asked":false`) || !strings.Contains(string(b), `"id":"x"`) {
		t.Errorf("%s", b)
	}
}

func TestSavedModelFollowsOnlyItsProvider(t *testing.T) {
	saved := map[string]string{"provider": "deepseek", "model": "deepseek-v4-flash", "backups": "off"}
	qs, _, err := Resolve(Inputs{Answers: map[string]string{"provider": "openai"}, Saved: saved})
	if err != nil {
		t.Fatal(err)
	}
	Defaults(qs)
	if m := find(t, qs, "model"); m.Value != "gpt-6-luna" {
		t.Errorf("model %q (%s): the old provider's model leaked", m.Value, m.Source)
	}
	if b := find(t, qs, "backups"); b.Value != "off" || b.Source != "saved" {
		t.Errorf("unrelated saved answers must stay: %+v", b)
	}
	qs, _, _ = Resolve(Inputs{Saved: saved})
	if m := find(t, qs, "model"); m.Value != "deepseek-v4-flash" || m.Source != "saved" {
		t.Errorf("same provider: saved model expected, got %+v", m)
	}
}

func TestEmptyAnswersAreNoAnswers(t *testing.T) {
	qs, _, err := Resolve(Inputs{Answers: map[string]string{"provider": "claude-code", "ack_subscription": "", "consent": "yes"}})
	if err != nil {
		t.Fatal(err)
	}
	if missing := Defaults(qs); strings.Join(missing, ",") != "ack_subscription" {
		t.Errorf("missing %v, want the acknowledgement", missing)
	}
	qs, _, _ = Resolve(Inputs{Answers: map[string]string{"provider": "openai", "base_url": "", "consent": "yes"}})
	if missing := Defaults(qs); len(missing) != 0 {
		t.Errorf("an empty base URL is the provider's own: missing %v", missing)
	}
}

func TestNonInteractiveAnthropicNeedsNoBaseURL(t *testing.T) {
	qs, _, _ := Resolve(Inputs{Answers: map[string]string{"provider": "anthropic"}})
	if missing := Defaults(qs); strings.Join(missing, ",") != "consent" {
		t.Errorf("missing %v, want only consent", missing)
	}
	if b := find(t, qs, "base_url"); b.Value != "" || b.Source != "default" {
		t.Errorf("base_url %+v", b)
	}
	qs, _, _ = Resolve(Inputs{Answers: map[string]string{"provider": "groq"}})
	if missing := Defaults(qs); strings.Join(missing, ",") != "model,consent" {
		t.Errorf("groq: missing %v, want model,consent", missing)
	}
}

// The provider choices say what a user accepts with them: the subscription
// lane quotes Anthropic's credential clause with its link and points to an
// API key, and DeepSeek says where it stores data.
func TestProviderChoicesStateTheirTerms(t *testing.T) {
	qs, _, err := Resolve(Inputs{Answers: map[string]string{"provider": "claude-code"}})
	if err != nil {
		t.Fatal(err)
	}
	options := map[string]Option{}
	for _, o := range find(t, qs, "provider").Options {
		options[o.Value] = o
	}
	ack := find(t, qs, "ack_subscription").Prompt
	for _, text := range []string{options["claude-code"].Caveat, ack} {
		for _, want := range []string{"may not collect, store, or intermediate Claude.ai credentials or session tokens",
			"https://code.claude.com/docs/en/legal-and-compliance", "API key"} {
			if !strings.Contains(text, want) {
				t.Errorf("subscription lane lacks %q: %s", want, text)
			}
		}
	}
	if c := options["deepseek"].Caveat; !strings.Contains(c, "People's Republic of China") {
		t.Errorf("deepseek caveat does not say where data is stored: %q", c)
	}
	for _, p := range []string{"anthropic", "openai", "ollama"} {
		if strings.Contains(options[p].Caveat, "China") {
			t.Errorf("%s caveat names China: %q", p, options[p].Caveat)
		}
	}
}

func TestResolveServerOnlyAsksNoClientQuestion(t *testing.T) {
	asked := false
	qs, extra, err := Resolve(Inputs{Answers: map[string]string{"role": "server"}, ReferencePieces: 3,
		Backfill: func(string, bool, bool, bool) Backlog { asked = true; return claudeBacklog(12, "≈ $0.40") }})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ids(qs), ","); got != "provider,model,backups,consent" {
		t.Errorf("questions %s, want provider,model,backups,consent", got)
	}
	if asked {
		t.Error("a server-only host estimated a backfill of transcripts it does not have")
	}
	if extra["role"] != "server" {
		t.Errorf("role %q, want server", extra["role"])
	}
	if _, extra, _ := Resolve(Inputs{}); extra["role"] != "both" {
		t.Errorf("default role %q, want both", extra["role"])
	}
	// An existing config's role wins: a contradicting answer names its key.
	cfg := adopted(t)
	if _, _, err := Resolve(Inputs{Config: cfg, Answers: map[string]string{"role": "server"}}); err == nil || !strings.Contains(err.Error(), "server.role") {
		t.Errorf("role against an adopted config: %v", err)
	}
	if _, _, err := Resolve(Inputs{Answers: map[string]string{"role": "client"}}); err == nil {
		t.Error("role=client accepted")
	}
}

// The acknowledgement a client's setup asks is the one connect asks in its
// plan: one builder, so their words cannot drift.
func TestSubscriptionQuestionIsTheBuildersOne(t *testing.T) {
	cfg := config.Default(paths.Dirs{Data: "/d"}, "/home/u")
	cfg.Server.Mode = "remote"
	cfg.LLM.Provider = "claude-code"
	qs, _, err := Resolve(Inputs{Config: &cfg})
	if err != nil {
		t.Fatal(err)
	}
	got, want := find(t, qs, "ack_subscription"), SubscriptionQuestion(true)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("builder's question %+v differs from SubscriptionQuestion(true) %+v", got, want)
	}
	if !strings.Contains(want.Prompt, "server's host") || !want.Required || len(want.Options) != 1 || want.Options[0].Value != "yes" {
		t.Errorf("question: %+v", want)
	}
	if local := SubscriptionQuestion(false); strings.Contains(local.Prompt, "server's host") {
		t.Errorf("local wording names a host: %s", local.Prompt)
	}
}

// runtime is a hidden answer like role (ruling R13): native when answered
// or saved, Docker otherwise, and Docker leaves no trace in the answers
// (its config and answers stay what they were before the native runtime).
func TestRuntimeAnswer(t *testing.T) {
	base := map[string]string{"provider": "deepseek"}
	with := func(k, v string) map[string]string {
		m := map[string]string{k: v}
		for bk, bv := range base {
			m[bk] = bv
		}
		return m
	}
	if _, extra, err := Resolve(Inputs{Answers: base}); err != nil || extra["runtime"] != "" {
		t.Errorf("default: %q %v", extra["runtime"], err)
	}
	if _, extra, err := Resolve(Inputs{Answers: with("runtime", "docker")}); err != nil || extra["runtime"] != "" {
		t.Errorf("docker answered: %q %v", extra["runtime"], err)
	}
	if _, extra, err := Resolve(Inputs{Answers: with("runtime", "native")}); err != nil || extra["runtime"] != "native" {
		t.Errorf("native answered: %q %v", extra["runtime"], err)
	}
	if _, extra, err := Resolve(Inputs{Answers: base, Saved: map[string]string{"runtime": "native"}}); err != nil || extra["runtime"] != "native" {
		t.Errorf("native saved: %q %v", extra["runtime"], err)
	}
	var ue *UsageError
	if _, _, err := Resolve(Inputs{Answers: with("runtime", "podman")}); !errors.As(err, &ue) || !strings.Contains(ue.Msg, "runtime=podman: docker or native") {
		t.Errorf("podman: %v", err)
	}
	both := with("runtime", "native")
	both["role"] = config.RoleServer
	if _, _, err := Resolve(Inputs{Answers: both}); !errors.As(err, &ue) ||
		ue.Msg != "a server-only host serves other PCs, which the native runtime cannot yet (loopback only): use the docker runtime there" {
		t.Errorf("native server-only host: %v", err)
	}
}

// On Windows the runtime defaults to native (decision 0080): an answer,
// a saved answer or an installed server's config still wins, and the role
// stays both.
func TestRuntimeDefaultIsTheCallers(t *testing.T) {
	base := map[string]string{"provider": "deepseek"}
	in := Inputs{Answers: base, DefaultRuntime: "native"}
	if _, extra, err := Resolve(in); err != nil || extra["runtime"] != "native" || extra["role"] != config.RoleBoth {
		t.Errorf("default native: %v %v", extra, err)
	}
	in.Answers = map[string]string{"provider": "deepseek", "runtime": "docker"}
	if _, extra, err := Resolve(in); err != nil || extra["runtime"] != "" {
		t.Errorf("docker answered: %q %v", extra["runtime"], err)
	}
	in.Answers, in.Saved = base, map[string]string{"runtime": "docker"}
	if _, extra, err := Resolve(in); err != nil || extra["runtime"] != "" {
		t.Errorf("docker saved: %q %v", extra["runtime"], err)
	}
	cfg := config.Default(paths.Dirs{Data: "/d", Config: "/c", State: "/s"}, "/home/u") // a Docker install
	in.Saved, in.Config = nil, &cfg
	if _, extra, err := Resolve(in); err != nil || extra["runtime"] != "" {
		t.Errorf("an installed Docker server: %q %v", extra["runtime"], err)
	}
}

// An installed server's runtime is config.toml's: another answer is
// refused with the command that moves the memory.
func TestRuntimeAnswerAgainstAConfig(t *testing.T) {
	d := paths.Dirs{Config: "/c", Data: "/d", State: "/s"}
	cfg := config.Default(d, "/h")
	var ue *UsageError
	if _, _, err := Resolve(Inputs{Config: &cfg, Answers: map[string]string{"runtime": "native"}}); !errors.As(err, &ue) || !strings.Contains(ue.Msg, "backsight server runtime switch native") {
		t.Errorf("native over docker: %v", err)
	}
	cfg.Server.Runtime = "native"
	if _, extra, err := Resolve(Inputs{Config: &cfg, Answers: map[string]string{}}); err != nil || extra["runtime"] != "native" {
		t.Errorf("a native config: %q %v", extra["runtime"], err)
	}
	if _, _, err := Resolve(Inputs{Config: &cfg, Answers: map[string]string{"runtime": "docker"}}); !errors.As(err, &ue) || !strings.Contains(ue.Msg, "backsight server runtime switch docker") {
		t.Errorf("docker over native: %v", err)
	}
}

func importEstimate(files int, cost string, err error) func(string, string) (string, int, string, error) {
	return func(p, _ string) (string, int, string, error) { return p, files, cost, err }
}

func TestImportQuestionDefaultsToNo(t *testing.T) {
	qs, _, err := Resolve(Inputs{Import: importEstimate(3, "≈ 0.01 USD", nil)})
	if err != nil {
		t.Fatal(err)
	}
	q := find(t, qs, "import")
	if q.Default != "no" || q.Recommended != "no" || q.Required {
		t.Errorf("import question = %+v", q)
	}
	if has(qs, "import_path") {
		t.Error("the folder is asked before the import is accepted")
	}
	if ids(qs)[len(qs)-1] != "consent" || slices.Index(ids(qs), "import") < slices.Index(ids(qs), "backups") {
		t.Errorf("order = %v, want import late, consent last", ids(qs))
	}
}

func TestImportPathAskedAfterYesWithItsCost(t *testing.T) {
	var path, model string
	est := func(p, m string) (string, int, string, error) {
		path, model = p, m
		return "/home/u/notes", 3, "≈ 0.01 USD, capped at 0.02 USD", nil
	}
	qs, _, err := Resolve(Inputs{Answers: map[string]string{"provider": "anthropic", "import": "yes"}, Import: est})
	if err != nil {
		t.Fatal(err)
	}
	q := find(t, qs, "import_path")
	if !q.Free || !q.Required || q.Value != "" {
		t.Errorf("import_path before an answer = %+v", q)
	}
	qs, _, err = Resolve(Inputs{Answers: map[string]string{"provider": "anthropic", "import": "yes", "import_path": "/notes"}, Import: est})
	if err != nil {
		t.Fatal(err)
	}
	q = find(t, qs, "import_path")
	// The answer is kept as the folder the estimate resolved: a rerun from
	// another directory names the same folder.
	if path != "/notes" || model != "claude-haiku-5-5" || q.Value != "/home/u/notes" || len(q.Options) != 1 || q.Options[0].Cost != "≈ 0.01 USD, capped at 0.02 USD" || !strings.Contains(q.Options[0].Label, "3 file") {
		t.Errorf("estimate for %q/%q, question %+v", path, model, q)
	}
}

func TestImportPathMustBeAFolder(t *testing.T) {
	_, _, err := Resolve(Inputs{Answers: map[string]string{"import": "yes", "import_path": "/nope"}, Import: importEstimate(0, "", errors.New("not a folder"))})
	var ue *UsageError
	if !errors.As(err, &ue) || !strings.Contains(ue.Msg, "import_path=/nope") {
		t.Errorf("err = %v", err)
	}
}

func TestNoImportQuestionOnAServerOnlyHost(t *testing.T) {
	qs, _, err := Resolve(Inputs{Answers: map[string]string{"role": "server"}, Import: importEstimate(1, "", nil)})
	if err != nil || has(qs, "import") {
		t.Errorf("questions %v", ids(qs))
	}
}

// A saved folder is not checked again: one deleted since the import must
// not stop every later setup (the import step says what became of it).
func TestSavedImportPathIsNotCheckedAgain(t *testing.T) {
	qs, _, err := Resolve(Inputs{Saved: map[string]string{"import": "yes", "import_path": "/gone"}, Import: importEstimate(0, "", errors.New("no such folder"))})
	if err != nil {
		t.Fatal(err)
	}
	if q := find(t, qs, "import_path"); q.Value != "/gone" || q.Source != "saved" {
		t.Errorf("import_path = %+v", q)
	}
}

// On the subscription lane, yes carries the caveat the backfill has.
func TestImportOnTheSubscriptionLaneHasACaveat(t *testing.T) {
	qs, _, err := Resolve(Inputs{Answers: map[string]string{"provider": "claude-code"}, Import: importEstimate(1, "", nil)})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range find(t, qs, "import").Options {
		if (o.Value == "yes") != strings.Contains(o.Caveat, "subscription") {
			t.Errorf("option %+v", o)
		}
	}
	qs, _, _ = Resolve(Inputs{Answers: map[string]string{"provider": "deepseek"}, Import: importEstimate(1, "", nil)})
	for _, o := range find(t, qs, "import").Options {
		if o.Caveat != "" {
			t.Errorf("caveat off the subscription lane: %+v", o)
		}
	}
}

// The briefing refresh floor: 6h by default, three presets priced with
// the chosen model, any duration typed, refused when it is none.
func TestBriefingRefreshQuestion(t *testing.T) {
	var pricedFor string
	price := func(model string) (float64, string) { pricedFor = model; return 0.04, "USD" }
	qs, _, err := Resolve(Inputs{Answers: map[string]string{"provider": "openai"}, RefreshPrice: price})
	if err != nil {
		t.Fatal(err)
	}
	q := find(t, qs, "briefing_refresh")
	if q.Default != "6h" || q.Recommended != "6h" || !q.Free || q.Required || !q.Asked() {
		t.Errorf("briefing_refresh: %+v", q)
	}
	if pricedFor != "gpt-6-luna" {
		t.Errorf("priced for %q, want the chosen provider's model", pricedFor)
	}
	want := map[string]string{ // typical rewrites a day × 30 × 0.04
		"1h":  "about 6.00 USD a month per active project (about 5 rewrites a day, 24 at most)",
		"6h":  "about 2.40 USD a month per active project (about 2 rewrites a day, 4 at most)",
		"24h": "about 1.20 USD a month per active project (1 rewrite a day at most)",
	}
	if len(q.Options) != len(want) {
		t.Fatalf("options %+v", q.Options)
	}
	for _, o := range q.Options {
		if o.Cost != want[o.Value] {
			t.Errorf("%s cost %q, want %q", o.Value, o.Cost, want[o.Value])
		}
	}
	if find(t, qs, "briefing_refresh").Options[2].Caveat == "" {
		t.Error("24h must say a briefing can be a day behind")
	}

	// No known price: the tokens instead of a sum.
	qs, _, _ = Resolve(Inputs{RefreshPrice: func(string) (float64, string) { return 0, "" }})
	if c := find(t, qs, "briefing_refresh").Options[1].Cost; c != "per active project: about 2 rewrites a day, 4 at most, about 105k input tokens each" {
		t.Errorf("unpriced cost %q", c)
	}

	// On a Claude subscription: no money, the plan's usage.
	qs, _, _ = Resolve(Inputs{Answers: map[string]string{"provider": "claude-code"}, RefreshPrice: price})
	if c := find(t, qs, "briefing_refresh").Options[1].Cost; strings.Contains(c, "USD") || !strings.Contains(c, "counted against your Claude plan") {
		t.Errorf("subscription cost %q", c)
	}

	// Defaults take 6h; a typed duration is kept in its normal form.
	qs, _, _ = Resolve(Inputs{})
	Defaults(qs)
	if v := Values(qs)["briefing_refresh"]; v != "6h" {
		t.Errorf("default %q, want 6h", v)
	}
	for in, out := range map[string]string{"90m": "90m", "360m": "6h", "0": "0", "24h": "24h"} {
		qs, _, err := Resolve(Inputs{Answers: map[string]string{"briefing_refresh": in}})
		if q := find(t, qs, "briefing_refresh"); err != nil || q.Value != out || q.Source != "answer" {
			t.Errorf("briefing_refresh=%s: %+v %v, want %s", in, q, err, out)
		}
	}
	for _, bad := range []string{"soon", "6", "-1h", "1.5s"} {
		_, _, err := Resolve(Inputs{Answers: map[string]string{"briefing_refresh": bad}})
		var ue *UsageError
		if !errors.As(err, &ue) || !strings.Contains(ue.Msg, "briefing_refresh="+bad) {
			t.Errorf("briefing_refresh=%s accepted: %v", bad, err)
		}
	}
}

// An existing config answers it, its key named on a contradiction; the
// same duration written otherwise is no contradiction.
func TestBriefingRefreshFromAnExistingConfig(t *testing.T) {
	cfg := adopted(t)
	qs, _, err := Resolve(Inputs{Config: cfg})
	if q := find(t, qs, "briefing_refresh"); err != nil || q.Value != "6h" || q.Source != "config" {
		t.Errorf("default config: %+v %v", q, err)
	}
	if err := cfg.Recall.BriefingRefreshInterval.UnmarshalText([]byte("1h")); err != nil {
		t.Fatal(err)
	}
	if qs, _, err := Resolve(Inputs{Config: cfg, Answers: map[string]string{"briefing_refresh": "60m"}}); err != nil || find(t, qs, "briefing_refresh").Value != "1h" {
		t.Errorf("60m against 1h: %v", err)
	}
	_, _, err = Resolve(Inputs{Config: cfg, Answers: map[string]string{"briefing_refresh": "6h"}})
	if err == nil || !strings.Contains(err.Error(), "recall.briefing_refresh_interval") {
		t.Errorf("6h against a config's 1h: %v", err)
	}
}

func TestPresetAnswerIDsAndNativeNormalization(t *testing.T) {
	tests := []struct {
		name                     string
		answerID, model, baseURL string
		wantPreset               bool
		wantAnswerID             string
		wantProvider             string
		wantModel                string
		wantBaseURL              string
	}{
		{name: "existing preset uses its provider id", answerID: "openai", wantPreset: true, wantAnswerID: "openai", wantProvider: "openai", wantModel: "gpt-6-luna"},
		{name: "Mistral alias uses the native OpenAI provider", answerID: "mistral", wantPreset: true, wantAnswerID: "mistral", wantProvider: "openai", wantModel: "mistral-5-flash", wantBaseURL: "https://api.mistral.ai/v1"},
		{name: "explicit Mistral overrides win", answerID: "mistral", model: "mistral-large", baseURL: "https://mistral.example.test/v1", wantPreset: true, wantAnswerID: "mistral", wantProvider: "openai", wantModel: "mistral-large", wantBaseURL: "https://mistral.example.test/v1"},
		{name: "custom OpenAI endpoint stays custom", answerID: "openai", model: "house-model", baseURL: "https://llm.example.test/v1", wantPreset: true, wantAnswerID: "openai", wantProvider: "openai", wantModel: "house-model", wantBaseURL: "https://llm.example.test/v1"},
		{name: "unlisted provider stays free text", answerID: "groq", model: "llama", wantProvider: "groq", wantModel: "llama"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			preset, ok := PresetFor(tc.answerID)
			if ok != tc.wantPreset {
				t.Fatalf("PresetFor(%q) found = %v, want %v", tc.answerID, ok, tc.wantPreset)
			}
			if ok && preset.AnswerID() != tc.wantAnswerID {
				t.Errorf("AnswerID() = %q, want %q", preset.AnswerID(), tc.wantAnswerID)
			}
			provider, model, baseURL := NormalizeProvider(tc.answerID, tc.model, tc.baseURL)
			if provider != tc.wantProvider || model != tc.wantModel || baseURL != tc.wantBaseURL {
				t.Errorf("NormalizeProvider(%q, %q, %q) = (%q, %q, %q), want (%q, %q, %q)",
					tc.answerID, tc.model, tc.baseURL, provider, model, baseURL, tc.wantProvider, tc.wantModel, tc.wantBaseURL)
			}
		})
	}
}

func TestMistralAndOpenAIProviderQuestionsStayDistinct(t *testing.T) {
	tests := []struct {
		answerID    string
		wantLabel   string
		wantModel   string
		wantBaseURL string
	}{
		{answerID: "mistral", wantLabel: "Mistral API key", wantModel: "mistral-5-flash", wantBaseURL: "https://api.mistral.ai/v1"},
		{answerID: "openai", wantLabel: "OpenAI API key, or an OpenAI-compatible URL", wantModel: "gpt-6-luna"},
	}
	for _, tc := range tests {
		t.Run(tc.answerID, func(t *testing.T) {
			qs, _, err := Resolve(Inputs{Answers: map[string]string{"provider": tc.answerID}})
			if err != nil {
				t.Fatal(err)
			}
			provider := find(t, qs, "provider")
			seen := map[string]bool{}
			var option *Option
			for i := range provider.Options {
				o := &provider.Options[i]
				if seen[o.Value] {
					t.Errorf("duplicate provider option %q", o.Value)
				}
				seen[o.Value] = true
				if o.Value == tc.answerID {
					option = o
				}
			}
			if option == nil || option.Label != tc.wantLabel {
				t.Errorf("provider option = %+v, want label %q", option, tc.wantLabel)
			}
			if model := find(t, qs, "model"); model.Default != tc.wantModel {
				t.Errorf("model default = %q, want %q", model.Default, tc.wantModel)
			}
			if base := find(t, qs, "base_url"); base.Default != tc.wantBaseURL {
				t.Errorf("base URL default = %q, want %q", base.Default, tc.wantBaseURL)
			}
		})
	}
}

func TestAnExistingConfigMapsNativeProviderIdentity(t *testing.T) {
	tests := []struct {
		name       string
		llm        config.LLM
		wantID     string
		contradict string
	}{
		{name: "native Mistral triple", llm: config.LLM{Provider: "openai", Model: "mistral-small-2603", BaseURL: "https://api.mistral.ai/v1"}, wantID: "mistral", contradict: "openai"},
		{name: "model-only change keeps Mistral identity", llm: config.LLM{Provider: "openai", Model: "mistral-5-nano", BaseURL: "https://api.mistral.ai/v1"}, wantID: "mistral", contradict: "openai"},
		{name: "native OpenAI triple", llm: config.LLM{Provider: "openai", Model: "gpt-6-luna"}, wantID: "openai", contradict: "mistral"},
		{name: "Mistral model on a custom endpoint stays OpenAI-compatible", llm: config.LLM{Provider: "openai", Model: "mistral-5-flash", BaseURL: "https://llm.example.test/v1"}, wantID: "openai", contradict: "mistral"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := adopted(t)
			cfg.LLM = tc.llm
			qs, _, err := Resolve(Inputs{Config: cfg, Answers: map[string]string{"provider": tc.wantID}})
			if err != nil {
				t.Fatal(err)
			}
			if provider := find(t, qs, "provider"); provider.Value != tc.wantID || provider.Source != "config" {
				t.Errorf("provider = %+v, want config identity %q", provider, tc.wantID)
			}
			if model := find(t, qs, "model"); model.Value != tc.llm.Model || model.Source != "config" {
				t.Errorf("model = %+v, want config model %q", model, tc.llm.Model)
			}
			if base := find(t, qs, "base_url"); base.Value != tc.llm.BaseURL || base.Source != "config" {
				t.Errorf("base URL = %+v, want config value %q", base, tc.llm.BaseURL)
			}
			_, _, err = Resolve(Inputs{Config: cfg, Answers: map[string]string{"provider": tc.contradict}})
			var ue *UsageError
			if !errors.As(err, &ue) || !strings.Contains(ue.Msg, "llm.provider") {
				t.Errorf("provider=%s against this config: %v, want an llm.provider contradiction", tc.contradict, err)
			}
		})
	}
}

func TestPreviewQuestionRequiredExactlyForMistral5(t *testing.T) {
	for _, model := range []string{"mistral-5-flash", "mistral-5-0-flash", "mistral-5-nano", "mistral-5-0-nano"} {
		qs, _, err := Resolve(Inputs{Answers: map[string]string{"provider": "mistral", "model": model}})
		if err != nil {
			t.Fatalf("%s: %v", model, err)
		}
		q := find(t, qs, "ack_preview")
		want := PreviewQuestion(false)
		if !q.Required || q.Prompt != want.Prompt || !reflect.DeepEqual(q.Options, want.Options) {
			t.Errorf("%s: question %+v, builder %+v", model, q, want)
		}
	}
	for _, tc := range []struct{ provider, model string }{
		{"mistral", "mistral-small-2603"},
		{"mistral", "mistral-5-flash-latest"},
		{"openai", "gpt-6-luna"},
		{"anthropic", "claude-haiku-5-5"},
	} {
		qs, _, err := Resolve(Inputs{Answers: map[string]string{"provider": tc.provider, "model": tc.model}})
		if err != nil {
			t.Fatal(err)
		}
		if has(qs, "ack_preview") {
			t.Errorf("%s/%s unexpectedly asks Preview acknowledgment", tc.provider, tc.model)
		}
	}

	local, remote := PreviewQuestion(false), PreviewQuestion(true)
	for _, want := range []string{"Public Preview", "training", "no data-collection opt-out", "no ZDR", consent.PreviewNoticeURL, consent.PreviewLifecycleURL, "existing memories", "future", "backfill=yes", "import=yes"} {
		if !strings.Contains(strings.ToLower(local.Prompt), strings.ToLower(want)) {
			t.Errorf("Preview prompt lacks %q: %s", want, local.Prompt)
		}
	}
	if !remote.Required || len(remote.Options) != 1 || remote.Options[0].Value != "yes" || !strings.Contains(remote.Prompt, "server's host") {
		t.Errorf("remote Preview question: %+v", remote)
	}
	if strings.Contains(local.Prompt, "server's host") {
		t.Errorf("local Preview prompt names a remote host: %s", local.Prompt)
	}
}

func TestPreviewHistoricalQuestionsDefaultAndRecommendNo(t *testing.T) {
	inputs := func(model string) Inputs {
		return Inputs{Answers: map[string]string{"provider": "mistral", "model": model, "ack_preview": "yes", "tools": ToolsCodex, "consent": "yes"},
			Codex: true,
			Backfill: func(string, bool, bool, bool) Backlog {
				return Backlog{Tools: []ToolSessions{{Tool: ToolsCodex, Sessions: 3}}, Cost: "3 USD"}
			},
			Import:      importEstimate(2, "2 USD", nil),
			CodexImport: func(string) (int, string) { return 2, "2 USD" }}
	}
	qs, _, err := Resolve(inputs("mistral-5-flash"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"backfill", "import", "codex_import"} {
		q := find(t, qs, id)
		if q.Default != "no" || q.Recommended != "no" {
			t.Errorf("%s defaults to %q/%q, want no/no", id, q.Default, q.Recommended)
		}
		for _, o := range q.Options {
			if o.Value == "yes" && !strings.Contains(o.Caveat, "Public Preview") {
				t.Errorf("%s yes option lacks its separate Preview terms: %+v", id, o)
			}
			if o.Value == "yes" && id != "import" && o.Cost == "" {
				t.Errorf("%s yes option lacks its cost: %+v", id, o)
			}
		}
	}
	withImport := inputs("mistral-5-flash")
	withImport.Answers["import"] = "yes"
	withImport.Answers["import_path"] = "/notes"
	qs, _, err = Resolve(withImport)
	if err != nil {
		t.Fatal(err)
	}
	if q := find(t, qs, "import_path"); len(q.Options) != 1 || q.Options[0].Cost != "2 USD" || !strings.Contains(q.Options[0].Caveat, "Public Preview") {
		t.Errorf("the import confirmation lacks its cost and Preview terms: %+v", q)
	}

	qs, _, err = Resolve(inputs("mistral-small-2603"))
	if err != nil {
		t.Fatal(err)
	}
	if q := find(t, qs, "backfill"); q.Default != "yes" || q.Recommended != "yes" {
		t.Errorf("Small 4 backfill changed: %+v", q)
	}
	if q := find(t, qs, "codex_import"); q.Default != "no" || q.Recommended != "yes" {
		t.Errorf("Small 4 Codex import changed: %+v", q)
	}
}

func TestPreviewSavedAnswerRequiresExactScope(t *testing.T) {
	const baseURL = "https://api.mistral.ai/v1"
	saved := map[string]string{"provider": "mistral", "model": "mistral-5-flash", "base_url": baseURL, "ack_preview": "yes"}
	provider, model, base := NormalizeProvider("mistral", "mistral-5-flash", baseURL)
	recorded := NewPreviewScope(provider, model, base, "host-1", "", "epoch-1")
	recorded.Acknowledged = true
	resolve := func(answers map[string]string, record *consent.Record, epoch string) Question {
		t.Helper()
		qs, _, err := Resolve(Inputs{Answers: answers, Saved: saved, PreviewConsent: record, ConsentEpoch: epoch})
		if err != nil {
			t.Fatal(err)
		}
		return find(t, qs, "ack_preview")
	}
	if q := resolve(nil, &recorded, ""); q.Value != "yes" || q.Source != "saved" {
		t.Errorf("the same scope did not resume: %+v", q)
	}
	if q := resolve(nil, nil, ""); !q.Asked() {
		t.Errorf("a saved yes without its record resumed: %+v", q)
	}
	for name, answers := range map[string]map[string]string{
		"provider": {"provider": "anthropic", "model": "mistral-5-flash", "base_url": ""},
		"model":    {"model": "mistral-5-nano"},
		"endpoint": {"base_url": "https://llm.example.test/v1"},
	} {
		if q := resolve(answers, &recorded, ""); !q.Asked() {
			t.Errorf("%s change reused the old acknowledgment: %+v", name, q)
		}
	}
	oldTerms := recorded
	oldTerms.TermsVersion = "older"
	if q := resolve(nil, &oldTerms, ""); !q.Asked() {
		t.Errorf("a terms change reused the old acknowledgment: %+v", q)
	}
	if q := resolve(nil, &recorded, "epoch-2"); !q.Asked() {
		t.Errorf("an epoch change reused the old acknowledgment: %+v", q)
	}
}

func TestAnExistingConfigIdentityForNativeLLM(t *testing.T) {
	tests := []struct {
		name     string
		llm      config.LLM
		wantID   string
		wantHost string
	}{
		{name: "Mistral endpoint", llm: config.LLM{Provider: "openai", Model: "mistral-small-2603", BaseURL: "https://api.mistral.ai/v1"}, wantID: "mistral", wantHost: "api.mistral.ai"},
		{name: "host case port and trailing dot normalize", llm: config.LLM{Provider: "openai", Model: "mistral-small-2603", BaseURL: "https://API.MISTRAL.AI.:443/v1"}, wantID: "mistral", wantHost: "api.mistral.ai"},
		{name: "model-only change keeps identity", llm: config.LLM{Provider: "openai", Model: "mistral-5-nano", BaseURL: "https://api.mistral.ai/v1"}, wantID: "mistral", wantHost: "api.mistral.ai"},
		{name: "model name never claims a custom endpoint", llm: config.LLM{Provider: "openai", Model: "mistral-5-flash", BaseURL: "https://LLM.Example.Test:8443/v1"}, wantID: "openai", wantHost: "llm.example.test"},
		{name: "model name never claims an empty endpoint", llm: config.LLM{Provider: "openai", Model: "mistral-5-flash"}, wantID: "openai"},
		{name: "native provider must also match", llm: config.LLM{Provider: "anthropic", Model: "mistral-5-flash", BaseURL: "https://api.mistral.ai/v1"}, wantID: "anthropic", wantHost: "api.mistral.ai"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			answerID, host := IdentityForConfig(tc.llm)
			if answerID != tc.wantID || host != tc.wantHost {
				t.Errorf("IdentityForConfig(%+v) = (%q, %q), want (%q, %q)", tc.llm, answerID, host, tc.wantID, tc.wantHost)
			}
		})
	}
}

// The Mistral preset is a Public Preview model: the provider choice and each
// Preview model say so before anything is picked, and the GA model is offered
// beside them, without that caveat.
func TestMistralOffersFlashNanoAndSmall4WithTheirTerms(t *testing.T) {
	qs, _, err := Resolve(Inputs{Answers: map[string]string{"provider": "mistral"}})
	if err != nil {
		t.Fatal(err)
	}
	terms := func(where, caveat string) {
		t.Helper()
		for _, want := range []string{"Public Preview", "training", "no data-collection opt-out", "ZDR", consent.PreviewNoticeURL} {
			if !strings.Contains(caveat, want) {
				t.Errorf("%s: the caveat lacks %q: %q", where, want, caveat)
			}
		}
	}
	for _, o := range find(t, qs, "provider").Options {
		if o.Value == "mistral" {
			terms("provider", o.Caveat)
		} else if strings.Contains(o.Caveat, "Public Preview") {
			t.Errorf("%s carries Mistral's caveat", o.Value)
		}
	}
	m := find(t, qs, "model")
	var ids []string
	for _, o := range m.Options {
		ids = append(ids, o.Value)
		switch {
		case config.IsMistral5Model(o.Value):
			terms(o.Value, o.Caveat)
		case o.Caveat != "":
			t.Errorf("%s: unexpected caveat %q", o.Value, o.Caveat)
		}
	}
	if want := []string{"mistral-5-flash", "mistral-5-nano", "mistral-small-2603"}; !reflect.DeepEqual(ids, want) || m.Default != want[0] || m.Recommended != want[0] {
		t.Errorf("options %v (default %q, recommended %q), want %v", ids, m.Default, m.Recommended, want)
	}
	// The default model asks for the acknowledgment without being named.
	if !has(qs, "ack_preview") {
		t.Error("the default model does not ask for its Preview acknowledgment")
	}
	// Another provider keeps its single preset option.
	qs, _, err = Resolve(Inputs{Answers: map[string]string{"provider": "openai"}})
	if err != nil {
		t.Fatal(err)
	}
	if o := find(t, qs, "model").Options; len(o) != 1 || o[0].Value != "gpt-6-luna" {
		t.Errorf("openai options %+v", o)
	}
}
