package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/Barben360/backsight/internal/backup"
	"github.com/Barben360/backsight/internal/guide"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/reference"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/server"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/target"
	"github.com/Barben360/backsight/internal/testtool"
)

func put(t *testing.T, p, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// fixture is a home with nothing installed, Docker running and no GPU.
type fixture struct {
	t    *testing.T
	home string
	env  Env
}

func newFixture(t *testing.T) *fixture {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	f := &fixture{t: t, home: home}
	f.env = Env{
		Dirs:       paths.Dirs{Data: filepath.Join(root, "data"), Config: filepath.Join(root, "config"), State: filepath.Join(root, "state"), Bin: filepath.Join(root, "bin")},
		Home:       home,
		Getenv:     func(string) string { return "" },
		ManagedDir: filepath.Join(root, "etc"),
		Docker:     func(context.Context) (string, error) { return "28.1.1", nil },
		GPUs:       func() []string { return nil },
		FreeBytes:  func(string) (uint64, error) { return 50e9, nil },
		Timeout:    2 * time.Second,
	}
	return f
}

func (f *fixture) run() Report { return Run(context.Background(), f.env) }

func (f *fixture) reference(url string) {
	put(f.t, filepath.Join(f.home, ".hindsight", "coding-agent.json"), `{"apiUrl":"`+url+`","apiToken":"fakevalue","bankId":"coding-agent::memoire"}`, 0o600)
	put(f.t, filepath.Join(f.home, ".claude", "settings.json"), `{"cleanupPeriodDays": 3650, "hooks":{"Stop":[{"hooks":[{"type":"command","command":"node /h/.hindsight/coding-agents/dist/claude-stop-hook.js"}]}]}}`, 0o600)
}

func check(t *testing.T, r Report, id string) Check {
	t.Helper()
	for _, c := range r.Checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no %q check in %+v", id, r.Checks)
	return Check{}
}

func expect(t *testing.T, c Check, status Status, inSummary string) {
	t.Helper()
	if c.Status != status || !strings.Contains(c.Summary, inSummary) {
		t.Errorf("%s: got %s %q, want %s containing %q", c.ID, c.Status, c.Summary, status, inSummary)
	}
}

// fakeServer fakes the endpoints doctor reads; observations carries tags lists.
func fakeServer(t *testing.T, observations ...string) *httptest.Server {
	return fakeServerWith(t, nil, observations...)
}

// fakeServerWith answers paths in overrides with their status and body first.
func fakeServerWith(t *testing.T, overrides map[string]reply, observations ...string) *httptest.Server {
	srv := httptest.NewServer(fakeHandler(overrides, observations...))
	t.Cleanup(srv.Close)
	return srv
}

func fakeHandler(overrides map[string]reply, observations ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fakevalue" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if o, ok := overrides[r.URL.EscapedPath()]; ok {
			w.WriteHeader(o.status)
			_, _ = w.Write([]byte(o.body))
			return
		}
		switch r.URL.EscapedPath() {
		case "/health":
			_, _ = w.Write([]byte(`{"status":"healthy","database":"connected"}`))
		case "/version":
			_, _ = w.Write([]byte(`{"api_version":"1.1.0"}`))
		case "/v1/default/banks":
			_, _ = w.Write([]byte(`{"banks":[{"bank_id":"coding-agent::memoire"}]}`))
		case "/v1/default/banks/coding-agent%3A%3Amemoire/stats":
			_, _ = w.Write([]byte(`{"total_nodes":323,"total_documents":11,"failed_operations":0,"pending_consolidation":2}`))
		case "/v1/default/banks/coding-agent%3A%3Amemoire/memories/list":
			// tags filter as the server does (strict: an untagged one is out)
			q := r.URL.Query()
			items := []string{}
			for i, tags := range observations {
				var have []string
				_ = json.Unmarshal([]byte(tags), &have)
				if q.Has("tags") && !slices.ContainsFunc(q["tags"], func(t string) bool { return slices.Contains(have, t) }) {
					continue
				}
				items = append(items, `{"id":"o`+string(rune('a'+i))+`","fact_type":"observation","tags":`+tags+`}`)
			}
			_, _ = w.Write([]byte(`{"items":[` + strings.Join(items, ",") + `],"total":` + strconv.Itoa(len(items)) + `}`))
		case "/v1/default/banks/coding-agent%3A%3Amemoire/tags":
			counts := map[string]int{}
			for _, tags := range observations {
				var have []string
				_ = json.Unmarshal([]byte(tags), &have)
				for _, t := range have {
					if strings.HasPrefix(t, strings.TrimSuffix(r.URL.Query().Get("q"), "*")) {
						counts[t]++
					}
				}
			}
			items := []string{}
			for _, t := range slices.Sorted(maps.Keys(counts)) {
				items = append(items, `{"tag":`+strconv.Quote(t)+`,"count":`+strconv.Itoa(counts[t])+`}`)
			}
			_, _ = w.Write([]byte(`{"items":[` + strings.Join(items, ",") + `],"total":` + strconv.Itoa(len(items)) + `}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

type reply struct {
	status int
	body   string
}

const (
	statsPath = "/v1/default/banks/coding-agent%3A%3Amemoire/stats"
	listPath  = "/v1/default/banks/coding-agent%3A%3Amemoire/memories/list"
)

func TestNothingInstalled(t *testing.T) {
	f := newFixture(t)
	r := f.run()
	cfg := check(t, r, "config")
	expect(t, cfg, Info, "not set up")
	if !strings.Contains(cfg.Detail, "backsight setup") || strings.Contains(cfg.Detail, "M4") {
		t.Errorf("config detail must point at setup: %q", cfg.Detail)
	}
	expect(t, check(t, r, "server"), Info, "no server")
	expect(t, check(t, r, "reference"), OK, "no older Hindsight install")
	expect(t, check(t, r, "docker"), OK, "28.1.1")
	ret := check(t, r, "retention")
	expect(t, ret, Warn, "30 days")
	if !strings.Contains(ret.Fix, "backsight client retention") || !strings.Contains(ret.Fix, "3650") {
		t.Errorf("retention fix: %q", ret.Fix)
	}
	expect(t, check(t, r, "gpu"), Info, "no GPU detected")
	if r.Errors != 0 {
		t.Errorf("a fresh machine has nothing broken: %+v", r)
	}
}

func TestReferenceInstallHealthy(t *testing.T) {
	f := newFixture(t)
	srv := fakeServer(t, `["project:a"]`, `[]`, `["source:chat"]`)
	f.reference(srv.URL)
	r := f.run()
	expect(t, check(t, r, "server"), OK, "1.1.0")
	if s := check(t, r, "server"); !strings.Contains(s.Summary, "reference") {
		t.Errorf("server summary must name its source: %q", s.Summary)
	}
	expect(t, check(t, r, "bank"), OK, "323")
	expect(t, check(t, r, "untagged"), Warn, "2 of 3")
	ref := check(t, r, "reference")
	expect(t, ref, Info, "backsight client retire unwires them")
	if !strings.Contains(ref.Detail, "npm-plugin-hook") {
		t.Errorf("pieces missing from detail: %q", ref.Detail)
	}
	expect(t, check(t, r, "retention"), OK, "3650 days")
	if r.Errors != 0 || r.Server == nil || r.Server.Source != "reference" {
		t.Errorf("%+v", r)
	}
}

func TestAllObservationsTagged(t *testing.T) {
	f := newFixture(t)
	f.reference(fakeServer(t, `["project:a"]`, `["project:b","source:note"]`).URL)
	expect(t, check(t, f.run(), "untagged"), OK, "every")
}

// The control bank holds restore's epoch line, untagged by design: the
// untagged count reads the memory bank alone, so it never warns for it.
func TestUntaggedIgnoresTheControlBank(t *testing.T) {
	f := newFixture(t)
	control := "/v1/default/banks/coding-agent%3A%3Amemoire-control/memories/list"
	f.reference(fakeServerWith(t, map[string]reply{
		"/v1/default/banks": {200, `{"banks":[{"bank_id":"coding-agent::memoire"},{"bank_id":"coding-agent::memoire-control"}]}`},
		control:             {200, `{"items":[{"id":"c1","fact_type":"observation","tags":[]}],"total":1}`},
	}, `["project:a"]`).URL)
	r := f.run()
	expect(t, check(t, r, "untagged"), OK, "every observation has a project tag (1)")
	expect(t, check(t, r, "bank"), OK, "323")
}

func TestServerDown(t *testing.T) {
	f := newFixture(t)
	srv := fakeServer(t)
	url := srv.URL
	srv.Close()
	f.reference(url)
	r := f.run()
	srvCheck := check(t, r, "server")
	expect(t, srvCheck, Error, "unreachable")
	// backsight server start manages backsight's own server, not this one.
	if !strings.Contains(srvCheck.Fix, "older Hindsight server") || strings.Contains(srvCheck.Fix, "backsight server") {
		t.Errorf("fix for a reference server: %q", srvCheck.Fix)
	}
	for _, id := range []string{"bank", "untagged"} {
		expect(t, check(t, r, id), Info, "skipped")
	}
	if r.Errors != 1 {
		t.Errorf("errors = %d", r.Errors)
	}
}

// The server setup configured is down: the fix names the commands that
// manage it.
func TestConfiguredServerDown(t *testing.T) {
	f := newFixture(t)
	srv := fakeServer(t)
	url := srv.URL
	srv.Close()
	put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = "+testtool.TOMLStr(url)+"\nbank = \"coding-agent::memoire\"\n", 0o600)
	put(t, f.env.Dirs.SecretsFile(), "api_key = \"fakevalue\"\n", 0o600)
	c := check(t, f.run(), "server")
	expect(t, c, Error, "unreachable")
	for _, want := range []string{"backsight server status", "backsight server start"} {
		if !strings.Contains(c.Fix, want) {
			t.Errorf("fix lacks %q: %q", want, c.Fix)
		}
	}
	if strings.Contains(c.Fix, "docker compose") || strings.Contains(c.Fix, "reference") {
		t.Errorf("fix still names the reference stack: %q", c.Fix)
	}
}

func TestServerRejectsKey(t *testing.T) {
	f := newFixture(t)
	f.reference(fakeServer(t).URL)
	put(t, filepath.Join(f.home, ".hindsight", "coding-agent.json"), `{"apiUrl":"`+fakeServer(t).URL+`","apiToken":"wrong","bankId":"coding-agent::memoire"}`, 0o600)
	c := check(t, f.run(), "server")
	expect(t, c, Error, "API key")
	if strings.Contains(c.Summary+c.Detail+c.Fix, "wrong") {
		t.Errorf("token printed: %+v", c)
	}
}

func TestMissingBank(t *testing.T) {
	f := newFixture(t)
	srv := fakeServer(t)
	f.reference(srv.URL)
	put(t, filepath.Join(f.home, ".hindsight", "coding-agent.json"), `{"apiUrl":"`+srv.URL+`","apiToken":"fakevalue","bankId":"other"}`, 0o600)
	r := f.run()
	expect(t, check(t, r, "bank"), Error, "other")
	expect(t, check(t, r, "untagged"), Info, "skipped")
}

func TestBackSightConfigWinsOverReference(t *testing.T) {
	f := newFixture(t)
	srv := fakeServer(t)
	f.reference("http://127.0.0.1:1")
	put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = "+testtool.TOMLStr(srv.URL)+"\nbank = \"coding-agent::memoire\"\n", 0o600)
	put(t, f.env.Dirs.SecretsFile(), "api_key = \"fakevalue\"\n", 0o600)
	r := f.run()
	expect(t, check(t, r, "config"), OK, f.env.Dirs.ConfigFile())
	expect(t, check(t, r, "server"), OK, "config")
	if r.Server.URL != srv.URL {
		t.Errorf("target %+v", r.Server)
	}
}

func TestInvalidConfig(t *testing.T) {
	f := newFixture(t)
	put(t, f.env.Dirs.ConfigFile(), "[recall]\nmin_scor = 1\n", 0o600)
	r := f.run()
	c := check(t, r, "config")
	expect(t, c, Error, "invalid")
	if !strings.Contains(c.Detail, "recall.min_scor") {
		t.Errorf("detail must name the key: %q", c.Detail)
	}
}

func TestSecretsReadableByOthers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	f := newFixture(t)
	put(t, f.env.Dirs.ConfigFile(), "", 0o600)
	put(t, f.env.Dirs.SecretsFile(), "api_key = \"fakevalue\"\n", 0o644)
	c := check(t, f.run(), "config")
	expect(t, c, Error, "secrets")
	if !strings.Contains(c.Fix, "chmod 600") || strings.Contains(c.Summary+c.Detail+c.Fix, "fakevalue") {
		t.Errorf("%+v", c)
	}
}

// The server is another machine's: a client without Docker (a Mac, a
// laptop) lacks nothing, and Docker is not asked.
func TestDockerIsNotNeededOnAClient(t *testing.T) {
	f := newFixture(t)
	asked := false
	f.env.Docker = func(context.Context) (string, error) { asked = true; return "", exec.ErrNotFound }
	put(t, f.env.Dirs.ConfigFile(), "[server]\nmode = \"remote\"\nurl = \"http://100.64.0.7:8888\"\n", 0o600)
	c := check(t, f.run(), "docker")
	expect(t, c, Info, "another machine")
	if asked || c.Fix != "" {
		t.Errorf("asked Docker: %v, fix %q", asked, c.Fix)
	}
}

func TestDockerStates(t *testing.T) {
	f := newFixture(t)
	f.env.Docker = func(context.Context) (string, error) { return "", exec.ErrNotFound }
	expect(t, check(t, f.run(), "docker"), Warn, "not installed")
	f.env.Docker = func(context.Context) (string, error) { return "", errors.New("Cannot connect to the Docker daemon") }
	c := check(t, f.run(), "docker")
	expect(t, c, Warn, "not running")
	if !strings.Contains(c.Detail, "Cannot connect") || !strings.Contains(c.Fix, "systemctl start docker") || strings.Contains(c.Fix, "usermod") {
		t.Errorf("daemon down: %+v", c)
	}
	// Without the docker group the fix is the group, not a start.
	f.env.Docker = func(context.Context) (string, error) {
		return "", errors.New("docker info: permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock")
	}
	c = check(t, f.run(), "docker")
	expect(t, c, Warn, "cannot use it without sudo")
	if !strings.Contains(c.Fix, "sudo usermod -aG docker $USER") || !strings.Contains(c.Fix, "log out") {
		t.Errorf("permission: %+v", c)
	}
}

func TestRetentionManagedByPolicy(t *testing.T) {
	f := newFixture(t)
	put(t, filepath.Join(f.env.ManagedDir, "managed-settings.json"), `{"cleanupPeriodDays": 14}`, 0o644)
	c := check(t, f.run(), "retention")
	expect(t, c, Warn, "14 days")
	if !strings.Contains(c.Fix, "administrator") {
		t.Errorf("a managed value is not the user's to change: %q", c.Fix)
	}
}

func TestRetentionReportsTranscripts(t *testing.T) {
	f := newFixture(t)
	p := filepath.Join(f.home, ".claude", "projects", "-home-u-a", "s1.jsonl")
	put(t, p, strings.Repeat("x", 2048), 0o600)
	old := time.Date(2026, 9, 18, 0, 0, 0, 0, time.UTC)
	_ = os.Chtimes(p, old, old)
	c := check(t, f.run(), "retention")
	if !strings.Contains(c.Detail, "1 transcript") || !strings.Contains(c.Detail, "2026-09-18") {
		t.Errorf("detail: %q", c.Detail)
	}
}

func TestGPUReported(t *testing.T) {
	f := newFixture(t)
	f.env.GPUs = func() []string { return []string{"AMD ROCm (/dev/kfd)"} }
	c := check(t, f.run(), "gpu")
	expect(t, c, Info, "AMD ROCm")
	if !strings.Contains(c.Summary, "not used: the reranker runs on the CPU") {
		t.Errorf("must say the GPU is not used: %q", c.Summary)
	}
	if c.Fix != "a GPU reranker in the server's compose.override.yaml: backsight guide gpu-reranker" {
		t.Errorf("must point to the GPU reranker guide: %q", c.Fix)
	}
}

// A reranker the user set in the server's compose.override.yaml is reported
// as theirs, and the guide is no longer offered.
func TestGPUOwnRerankerFromOverride(t *testing.T) {
	f := newFixture(t)
	f.env.GPUs = func() []string { return []string{"render node renderD128 (Vulkan)"} }
	put(t, filepath.Join(f.env.Dirs.Data, "server", "compose.override.yaml"), `services:
  hindsight:
    environment:
      # HINDSIGHT_API_RERANKER_PROVIDER: tei
      HINDSIGHT_API_RERANKER_PROVIDER: "cohere"
`, 0o600)
	c := check(t, f.run(), "gpu")
	expect(t, c, Info, "your own reranker (provider cohere, in compose.override.yaml)")
	if !strings.Contains(c.Summary, "renderD128") || c.Fix != "" {
		t.Errorf("summary must keep the GPUs, without a fix: %+v", c)
	}
}

// The override's list form (- KEY=value) counts too, and a reranker is
// reported even where no GPU is seen (a service on another machine).
func TestGPUOwnRerankerListFormNoGPU(t *testing.T) {
	f := newFixture(t)
	put(t, filepath.Join(f.env.Dirs.Data, "server", "compose.override.yaml"), "services:\n  hindsight:\n    environment:\n      - HINDSIGHT_API_RERANKER_PROVIDER=tei\n", 0o600)
	c := check(t, f.run(), "gpu")
	expect(t, c, Info, "your own reranker (provider tei, in compose.override.yaml)")
}

// A quoted list item (- "KEY=value") counts too.
func TestGPUOwnRerankerQuotedListForm(t *testing.T) {
	f := newFixture(t)
	put(t, filepath.Join(f.env.Dirs.Data, "server", "compose.override.yaml"), "services:\n  hindsight:\n    environment:\n      - \"HINDSIGHT_API_RERANKER_PROVIDER=tei\"\n", 0o600)
	c := check(t, f.run(), "gpu")
	expect(t, c, Info, "your own reranker (provider tei, in compose.override.yaml)")
}

// The CPU providers backsight renders itself are not a reranker of the
// user's own: the GPU stays unused and the guide is still offered.
func TestGPUOverrideCPUProviderIsNotOwn(t *testing.T) {
	for _, p := range []string{"local", "ONNX"} {
		f := newFixture(t)
		f.env.GPUs = func() []string { return []string{"NVIDIA (/dev/nvidiactl)"} }
		put(t, filepath.Join(f.env.Dirs.Data, "server", "compose.override.yaml"), "services:\n  hindsight:\n    environment:\n      HINDSIGHT_API_RERANKER_PROVIDER: "+p+"\n", 0o600)
		c := check(t, f.run(), "gpu")
		if !strings.Contains(c.Summary, "not used: the reranker runs on the CPU") || !strings.Contains(c.Fix, "backsight guide gpu-reranker") {
			t.Errorf("provider %s: %+v", p, c)
		}
	}
}

// Through Run: on a client or a native server the override is not read, so
// a reranker there does not hide "not used"; with a config that does not
// load, the override in the default server directory is still read.
func TestGPUOverrideGatedByConfig(t *testing.T) {
	override := "services:\n  hindsight:\n    environment:\n      HINDSIGHT_API_RERANKER_PROVIDER: tei\n"
	cases := []struct{ name, config, inSummary string }{
		{"remote", "[server]\nmode = \"remote\"\nurl = \"http://127.0.0.1:1\"\n", "the server runs on another PC"},
		{"native", "[server]\nruntime = \"native\"\nurl = \"http://127.0.0.1:1\"\n", "not used: the reranker runs on the CPU"},
		{"broken config", "[server\n", "your own reranker (provider tei"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "native" {
				testtool.SkipMacOS(t, "the native runtime is refused there (config.NativeRefusal)")
			}
			f := newFixture(t)
			f.env.GPUs = func() []string { return []string{"NVIDIA (/dev/nvidiactl)"} }
			put(t, f.env.Dirs.ConfigFile(), tc.config, 0o600)
			put(t, filepath.Join(f.env.Dirs.Data, "server", "compose.override.yaml"), override, 0o600)
			c := check(t, f.run(), "gpu")
			if !strings.Contains(c.Summary, tc.inSummary) {
				t.Errorf("summary %q, want %q", c.Summary, tc.inSummary)
			}
		})
	}
}

// A TEI reranker started without a tokenizer worker limit starts one per CPU
// core, each holding its own tokenizer in host RAM (issue 345): the gpu
// check warns and names the two lines to add. A limit as a flag or an
// environment variable, or a llama.cpp reranker, warns nothing; a limit
// only in a comment does not count.
func TestGPUTEIWithoutTokenizationWorkers(t *testing.T) {
	const tei = "services:\n  reranker:\n    image: ghcr.io/huggingface/text-embeddings-inference:86-1.9.4\n    command:\n      - --model-id\n      - cross-encoder/mmarco-mMiniLMv2-L12-H384-v1\n%s  hindsight:\n    environment:\n      HINDSIGHT_API_RERANKER_PROVIDER: tei\n"
	const llama = "services:\n  reranker:\n    image: ghcr.io/ggml-org/llama.cpp:server-vulkan-b11723\n  hindsight:\n    environment:\n      HINDSIGHT_API_RERANKER_PROVIDER: cohere\n"
	cases := []struct {
		name, override string
		status         Status
	}{
		{"no limit", fmt.Sprintf(tei, ""), Warn},
		{"limit only in a comment", fmt.Sprintf(tei, "      # - --tokenization-workers\n      #TOKENIZATION_WORKERS: 2\n"), Warn},
		{"flag", fmt.Sprintf(tei, "      - --tokenization-workers\n      - \"2\"\n"), Info},
		{"flag with equals", fmt.Sprintf(tei, "      - --tokenization-workers=2\n"), Info},
		{"environment", fmt.Sprintf(tei, "    environment:\n      TOKENIZATION_WORKERS: \"2\"\n"), Info},
		{"llama.cpp", llama, Info},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.env.GPUs = func() []string { return []string{"NVIDIA (/dev/nvidiactl)"} }
			put(t, filepath.Join(f.env.Dirs.Data, "server", "compose.override.yaml"), tc.override, 0o600)
			c := check(t, f.run(), "gpu")
			expect(t, c, tc.status, "your own reranker (provider ")
			if tc.status == Info {
				if c.Fix != "" {
					t.Errorf("nothing to fix: %+v", c)
				}
				return
			}
			if !strings.Contains(c.Detail, "one tokenizer per CPU core") || !strings.Contains(c.Fix, "--tokenization-workers") || !strings.Contains(c.Fix, "docker compose up -d reranker") || !strings.Contains(c.Fix, "backsight guide gpu-reranker") {
				t.Errorf("warning: %+v", c)
			}
		})
	}
}

// Only commented-out lines, or an override about something else: the CPU
// reranker, and the guide is offered.
func TestGPUOverrideWithoutReranker(t *testing.T) {
	f := newFixture(t)
	f.env.GPUs = func() []string { return []string{"NVIDIA (/dev/nvidiactl)"} }
	put(t, filepath.Join(f.env.Dirs.Data, "server", "compose.override.yaml"), "services:\n  hindsight:\n    environment:\n      #HINDSIGHT_API_RERANKER_PROVIDER: tei\n      HINDSIGHT_API_RERANKER_MAX_CANDIDATES: \"20\"\n", 0o600)
	c := check(t, f.run(), "gpu")
	expect(t, c, Info, "not used: the reranker runs on the CPU")
	if !strings.Contains(c.Fix, "backsight guide gpu-reranker") {
		t.Errorf("fix: %q", c.Fix)
	}
}

func TestGPUNoneNoFix(t *testing.T) {
	c := check(t, newFixture(t).run(), "gpu")
	expect(t, c, Info, "no GPU detected; the reranker runs on the CPU")
	if c.Fix != "" {
		t.Errorf("no GPU, nothing to offer: %q", c.Fix)
	}
}

func TestGPUCheckNativeAndRemote(t *testing.T) {
	gpus := []string{"NVIDIA (/dev/nvidiactl)"}
	native := checkGPU(gpuSetup{gpus: gpus, native: true})
	if !strings.Contains(native.Summary, "not used: the reranker runs on the CPU") || !strings.Contains(native.Fix, "needs the Docker runtime") || !strings.Contains(native.Fix, "backsight guide gpu-reranker") {
		t.Errorf("native: %+v", native)
	}
	remote := checkGPU(gpuSetup{gpus: gpus, remote: true})
	if !strings.Contains(remote.Summary, "the server runs on another PC") || remote.Fix != "" {
		t.Errorf("remote: %+v", remote)
	}
}

func TestDetectGPUsLinux(t *testing.T) {
	dev := t.TempDir()
	put(t, filepath.Join(dev, "kfd"), "", 0o600)
	put(t, filepath.Join(dev, "dri", "renderD128"), "", 0o600)
	got := strings.Join(detectGPUs("linux", "amd64", dev), "|")
	if !strings.Contains(got, "ROCm") || !strings.Contains(got, "renderD128") || strings.Contains(got, "NVIDIA") {
		t.Errorf("got %q", got)
	}
	if got := detectGPUs("darwin", "arm64", dev); len(got) != 1 || !strings.Contains(got[0], "Metal") {
		t.Errorf("darwin arm64: %v", got)
	}
}

func TestServerFailureBranches(t *testing.T) {
	cases := []struct {
		name      string
		overrides map[string]reply
		check     string
		status    Status
		inSummary string
	}{
		{"failed operations", map[string]reply{statsPath: {200, `{"total_nodes":3,"failed_operations":2}`}}, "bank", Warn, "bank coding-agent::memoire"},
		{"failed consolidation", map[string]reply{statsPath: {200, `{"total_nodes":3,"failed_consolidation":1}`}}, "bank", Warn, "bank coding-agent::memoire"},
		{"stats error", map[string]reply{statsPath: {500, `boom`}}, "bank", Error, "cannot read bank"},
		{"banks error", map[string]reply{"/v1/default/banks": {500, `boom`}}, "bank", Error, "cannot list banks"},
		{"list error", map[string]reply{listPath: {500, `boom`}}, "untagged", Error, "cannot list observations"},
		{"version fails", map[string]reply{"/version": {500, `boom`}}, "server", Error, "answered with an error"},
		{"health 503", map[string]reply{"/health": {503, `migrating`}}, "server", Error, "answered with an error"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			f.reference(fakeServerWith(t, c.overrides).URL)
			r := f.run()
			got := check(t, r, c.check)
			expect(t, got, c.status, c.inSummary)
			if c.status == Warn && (got.Detail == "" || got.Fix == "") {
				t.Errorf("a warning needs a detail and a fix: %+v", got)
			}
		})
	}
}

func TestInvalidReferenceURL(t *testing.T) {
	f := newFixture(t)
	f.reference("ftp://x")
	r := f.run()
	expect(t, check(t, r, "server"), Error, "unusable server URL")
	expect(t, check(t, r, "bank"), Info, "skipped")
}

func TestReferenceURLCredentialsNeverPrinted(t *testing.T) {
	f := newFixture(t)
	f.reference("http://u:fakepw@127.0.0.1:1")
	r := f.run()
	for _, c := range r.Checks {
		if strings.Contains(c.Summary+c.Detail+c.Fix, "fakepw") {
			t.Errorf("password printed in %+v", c)
		}
	}
}

// The server is reached at a LAN address (the client is pointed at a
// loopback fake, whatever this machine's addresses are): a warning with a
// fix that exists today, no TLS proxy promised.
func TestCleartextKeyWarned(t *testing.T) {
	srv := httptest.NewServer(fakeHandler(nil))
	t.Cleanup(srv.Close)
	old := serverClient
	serverClient = func(_, token string, timeout time.Duration) (*hindsight.Client, error) {
		return hindsight.New(srv.URL, token, timeout)
	}
	t.Cleanup(func() { serverClient = old })
	f := newFixture(t)
	f.reference("http://192.168.77.10:8888")
	c := check(t, f.run(), "server")
	expect(t, c, Warn, "Hindsight 1.1.0")
	if !strings.Contains(c.Detail, "unencrypted") || strings.Contains(c.Fix, "TLS") || !strings.Contains(c.Fix, "backsight server expose --private <tailnet address>") {
		t.Errorf("detail %q, fix %q", c.Detail, c.Fix)
	}
	f.reference("http://100.101.1.2:8888") // a tailnet address: information
	expect(t, check(t, f.run(), "server"), Info, "Hindsight 1.1.0")
}

// How the key travels, once the server answered: loopback and https say
// nothing; a tailnet address is Info (WireGuard encrypts it); any other
// host warns, with a fix that exists today (no TLS proxy promised).
func TestServerTransport(t *testing.T) {
	for url, want := range map[string]Status{
		"http://127.0.0.1:8888":       OK,
		"https://mem.example:443":     OK,
		"http://100.101.102.103:8888": Info,
		"http://host.tail1234.ts.net": Info,
		"http://192.168.1.10:8888":    Warn,
	} {
		st, detail, fix := transport(target.Target{URL: url})
		if st != want || strings.Contains(fix, "TLS") || (st != OK) != (detail != "") {
			t.Errorf("%s: %s %q %q, want %s", url, st, detail, fix, want)
		}
		if st == Info && !strings.Contains(detail, "WireGuard") {
			t.Errorf("%s: %q", url, detail)
		}
	}
}

// A valid config.toml without secrets.toml is a server without a key.
func TestConfigWithoutSecretsIsValid(t *testing.T) {
	f := newFixture(t)
	put(t, f.env.Dirs.ConfigFile(), "[server]\nbank = \"b\"\n", 0o600)
	expect(t, check(t, f.run(), "config"), OK, "config")
}

func TestRetentionBoundary(t *testing.T) {
	for days, want := range map[int]Status{364: Warn, 365: OK} {
		f := newFixture(t)
		put(t, filepath.Join(f.home, ".claude", "settings.json"), `{"cleanupPeriodDays": `+strconv.Itoa(days)+`}`, 0o600)
		c := check(t, f.run(), "retention")
		if c.Status != want {
			t.Errorf("%d days: %s", days, c.Status)
		}
		if want == Warn && !strings.Contains(c.Fix, filepath.Join(f.home, ".claude", "settings.json")) {
			t.Errorf("fix must name the user's settings file: %q", c.Fix)
		}
	}
}

func TestRetentionCorruptSettings(t *testing.T) {
	f := newFixture(t)
	put(t, filepath.Join(f.home, ".claude", "settings.json"), `{"cleanupPeriodDays": `, 0o600)
	c := check(t, f.run(), "retention")
	expect(t, c, Warn, "cannot read")
	if !strings.Contains(c.Detail, "settings.json") {
		t.Errorf("detail must name the file: %q", c.Detail)
	}
}

func TestMaintenanceLock(t *testing.T) {
	f := newFixture(t)
	expect(t, check(t, f.run(), "maintenance"), OK, "no maintenance")
	if _, err := os.Stat(f.env.Dirs.MaintenanceLock()); err == nil {
		t.Fatal("doctor must not leave a lock behind")
	}

	l, err := state.TryAcquire(f.env.Dirs.MaintenanceLock(), "backup create")
	if err != nil {
		t.Fatal(err)
	}
	expect(t, check(t, f.run(), "maintenance"), Info, "backup create")
	_ = l.Release()

	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	put(t, f.env.Dirs.MaintenanceLock(), `{"pid":`+strconv.Itoa(cmd.Process.Pid)+`,"command":"restore","since":"2026-10-24T08:00:00Z"}`, 0o600)
	c := check(t, f.run(), "maintenance")
	expect(t, c, Warn, "stale")
	if _, err := os.Stat(f.env.Dirs.MaintenanceLock()); err != nil {
		t.Error("a stale lock is reported, never removed by doctor")
	}
	if !strings.Contains(c.Fix, f.env.Dirs.MaintenanceLock()) {
		t.Errorf("fix must name the lock: %q", c.Fix)
	}
}

func TestDiskThresholds(t *testing.T) {
	for free, want := range map[uint64]Status{50e9: OK, 1e9: Warn, 100e6: Error} {
		f := newFixture(t)
		f.env.FreeBytes = func(string) (uint64, error) { return free, nil }
		if c := check(t, f.run(), "disk"); c.Status != want {
			t.Errorf("%d bytes free: %s %q", free, c.Status, c.Summary)
		}
	}
	f := newFixture(t)
	f.env.FreeBytes = func(string) (uint64, error) { return 0, errors.New("statfs: not supported") }
	expect(t, check(t, f.run(), "disk"), Info, "unknown")
}

func TestExistingParent(t *testing.T) {
	dir := t.TempDir()
	if got := existingParent(filepath.Join(dir, "a", "b")); got != dir {
		t.Errorf("got %s, want %s", got, dir)
	}
}

func TestFreeBytesOnRealDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("not implemented on Windows")
	}
	if n, err := FreeBytes(t.TempDir()); err != nil || n == 0 {
		t.Errorf("%d %v", n, err)
	}
}

func TestDetectGPUsOtherCases(t *testing.T) {
	dev := t.TempDir()
	if got := detectGPUs("linux", "amd64", dev); len(got) != 0 {
		t.Errorf("empty /dev: %v", got)
	}
	put(t, filepath.Join(dev, "nvidiactl"), "", 0o600)
	if got := detectGPUs("linux", "amd64", dev); len(got) != 1 || !strings.Contains(got[0], "NVIDIA") {
		t.Errorf("nvidia: %v", got)
	}
	for _, osArch := range [][2]string{{"windows", "amd64"}, {"darwin", "amd64"}} {
		if got := detectGPUs(osArch[0], osArch[1], dev); got != nil {
			t.Errorf("%v: %v", osArch, got)
		}
	}
}

func TestWritesCheck(t *testing.T) {
	f := newFixture(t)
	expect(t, check(t, f.run(), "writes"), OK, "0 note(s) queued")
	d := f.env.Dirs
	put(t, filepath.Join(d.OutboxDir(), "notes.jsonl"), `{"operation_id":"a","content":"x"}`+"\n", 0o600)
	put(t, filepath.Join(d.CursorsDir(), "s1.json"), `{"quarantined":true}`, 0o600)
	c := check(t, f.run(), "writes")
	expect(t, c, Warn, "1 note(s) queued, 1 session(s)")
	if !strings.Contains(c.Fix, "retry-quarantine") {
		t.Errorf("fix: %q", c.Fix)
	}
}

// hooks.outbox_warn_mb and hooks.outbox_max_mb set the thresholds.
func TestWritesCheckUsesConfiguredLimits(t *testing.T) {
	f := newFixture(t)
	d := f.env.Dirs
	put(t, filepath.Join(d.OutboxDir(), "notes.jsonl"), strings.Repeat("x", 1<<20+5), 0o600)
	expect(t, check(t, f.run(), "writes"), OK, "queued") // under the default 50 MB
	put(t, d.ConfigFile(), "[hooks]\noutbox_warn_mb = 1\noutbox_max_mb = 5\n", 0o600)
	c := check(t, f.run(), "writes")
	expect(t, c, Warn, "queued")
	if !strings.Contains(c.Fix, "server status") {
		t.Errorf("fix: %q", c.Fix)
	}
	put(t, d.ConfigFile(), "[hooks]\noutbox_warn_mb = 1\noutbox_max_mb = 1\n", 0o600)
	c = check(t, f.run(), "writes")
	expect(t, c, Error, "queued")
	if !strings.Contains(c.Fix, "outbox is full") {
		t.Errorf("fix: %q", c.Fix)
	}
}

// After the cut-over only leftovers remain: the check is OK, says the
// timer is disabled, and counts nothing as wired.
func TestCheckReferenceLeftovers(t *testing.T) {
	timer := reference.Piece{ID: "python-retro-timer", Where: "systemd memory-retro.timer, disabled", ReplacedIn: "M4"}
	c := checkReference(&reference.Install{Leftovers: []reference.Piece{timer}}, nil)
	if c.Status != OK || strings.Contains(c.Summary, "piece(s)") || !strings.Contains(c.Detail, "left on disk: python-retro-timer (systemd memory-retro.timer, disabled)") {
		t.Errorf("%+v", c)
	}
	hook := reference.Piece{ID: "python-search-hook", Where: "settings.json Stop", ReplacedIn: "M4"}
	c = checkReference(&reference.Install{Pieces: []reference.Piece{hook}, Leftovers: []reference.Piece{timer}}, nil)
	if c.Status != Info || !strings.HasPrefix(c.Summary, "1 piece(s) of an older Hindsight install wired") || !strings.Contains(c.Detail, "python-search-hook (settings.json Stop); left on disk: python-retro-timer") {
		t.Errorf("%+v", c)
	}
}

// A backfill paused on its budget is a warning with the way out; one in
// progress is information; a finished or absent one is OK.
func TestCheckBackfill(t *testing.T) {
	d := paths.Dirs{State: t.TempDir()}
	if c := checkBackfill(d); c.Status != OK || c.Summary != "no backfill pending" {
		t.Errorf("none: %+v", c)
	}
	set := func(b *state.Backfill) {
		if err := state.Update(d, "test", func(s *state.State) error { s.Backfill = b; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	set(&state.Backfill{Done: 0, Total: 2, Paused: "budget", SpentCost: 0.19, Currency: "USD", Sessions: []string{"a", "b"}})
	if c := checkBackfill(d); c.Status != Warn || !strings.Contains(c.Summary, "paused at 0/2: budget reached") || !strings.Contains(c.Fix, "--max-cost") {
		t.Errorf("budget: %+v", c)
	}
	set(&state.Backfill{Done: 1, Total: 2, Paused: "server", Sessions: []string{"b"}})
	if c := checkBackfill(d); c.Status != Warn || !strings.Contains(c.Summary, "paused at 1/2: server") {
		t.Errorf("server: %+v", c)
	}
	set(&state.Backfill{Done: 1, Total: 2, Sessions: []string{"b"}})
	if c := checkBackfill(d); c.Status != Info || !strings.Contains(c.Summary, "1/2") {
		t.Errorf("running: %+v", c)
	}
	set(&state.Backfill{Done: 2, Total: 2})
	if c := checkBackfill(d); c.Status != OK || !strings.Contains(c.Summary, "finished (2/2)") {
		t.Errorf("finished: %+v", c)
	}
}

// A session continued on two PCs is information, never a warning: nothing
// was lost, its shared part may be stored twice (decision 0073). Doctor
// names the sessions.
func TestSplitSessionIsInfo(t *testing.T) {
	f := newFixture(t)
	if c := check(t, f.run(), "split-session"); c.Status != OK || c.Summary != "no session continued on two PCs" {
		t.Errorf("none: %+v", c)
	}
	at := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	for _, s := range [][2]string{{"s1", "conversation:s1"}, {"s1", "conversation:s1@beta"}, {"s2", "conversation:s2"}} {
		if err := retain.RecordSplit(f.env.Dirs.State, s[0], s[1], at); err != nil {
			t.Fatal(err)
		}
	}
	c := check(t, f.run(), "split-session")
	if c.Status != Info || c.Summary != "2 session(s) continued on two PCs: their shared part may be stored twice" ||
		c.Detail != "s1, s2" || c.Fix != "" {
		t.Errorf("two: %+v", c)
	}
}

// unconfirmedEvent is a replace_unconfirmed telemetry line, as the flush
// writes it, at "at".
func unconfirmedEvent(at time.Time, session, document string) string {
	return `{"ts":"` + at.UTC().Format("2006-01-02T15:04:05.000Z") + `","event":"replace_unconfirmed","session":"` + session +
		`","document":"` + document + `","reason":"never readable","binary_version":"dev"}` + "\n"
}

// A session part given up unconfirmed warns, however old (no window:
// its turns stay missing until the session is sent again), naming its
// session's first 8 characters and the --since that reaches it, with the
// guide's section on it.
func TestDoctorReplaceUnconfirmedWarns(t *testing.T) {
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	f := newFixture(t)
	f.env.Now = func() time.Time { return now }
	dir := f.env.Dirs.TelemetryDir()
	old := now.Add(-40 * 24 * time.Hour) // September's file
	put(t, filepath.Join(dir, "events-"+old.Format("2006-01")+".jsonl"), unconfirmedEvent(old, "0123456789abcdef", "conversation:0123456789abcdef@beta"), 0o600)
	if c := check(t, f.run(), "replace-unconfirmed"); c.Status != OK || c.Detail != "" {
		t.Errorf("a session this PC did not send: %+v", c)
	}
	f.sentHere("0123456789abcdef")
	c := check(t, f.run(), "replace-unconfirmed")
	const ref = "troubleshooting#doctor-a-session-part-was-never-confirmed"
	if c.Status != Warn || !strings.HasPrefix(c.Detail, "since 2026-09-18: 01234567") ||
		c.Fix != "backsight retain resend-failed --plan --since 2026-09-18 lists them, with what sending each again whole costs; one that cannot go: backsight retain resend-failed --since 2026-09-18 --session <id> --dismiss (backsight guide "+ref+")" {
		t.Errorf("old: %+v", c)
	}
	corpus, err := guide.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tp := range corpus.Topics {
		for _, s := range tp.Sections {
			found = found || s.Ref() == ref
		}
	}
	if !found {
		t.Errorf("the docs have no section %s", ref)
	}
}

// At most 5 sessions are named, the oldest failure first; the count is
// all of them, and --since reaches the oldest.
func TestDoctorReplaceUnconfirmedNamesFive(t *testing.T) {
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	f := newFixture(t)
	f.env.Now = func() time.Time { return now }
	var b strings.Builder
	for i := 1; i <= 6; i++ { // one a day: the oldest, 6 days ago, dates "since"
		sid := "session" + strconv.Itoa(i) + "xyz"
		b.WriteString(unconfirmedEvent(now.Add(-time.Duration(i)*24*time.Hour), sid, "conversation:"+sid))
		f.sentHere(sid)
	}
	put(t, filepath.Join(f.env.Dirs.TelemetryDir(), "events-2026-10.jsonl"), b.String(), 0o600)
	c := check(t, f.run(), "replace-unconfirmed")
	want := "since 2026-10-22: session6, session5, session4, session3, session2, …"
	if c.Status != Warn || !strings.HasPrefix(c.Summary, "6 session(s)") || !strings.HasPrefix(c.Detail, want) {
		t.Errorf("got %q %q\nwant %q", c.Summary, c.Detail, want)
	}
}

// Telemetry that cannot be read warns, saying so: the check cannot tell
// whether a part was given up.
func TestDoctorReplaceUnconfirmedUnreadableTelemetry(t *testing.T) {
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	f := newFixture(t)
	f.env.Now = func() time.Time { return now }
	if err := os.MkdirAll(filepath.Join(f.env.Dirs.TelemetryDir(), "events-2026-10.jsonl"), 0o700); err != nil { // a directory: unreadable
		t.Fatal(err)
	}
	if c := check(t, f.run(), "replace-unconfirmed"); c.Status != Warn || c.Summary != "telemetry unreadable" || c.Detail == "" {
		t.Errorf("%+v", c)
	}
}

// A server-only host runs no flush: the check is not a client's there.
func TestDoctorReplaceUnconfirmedNotAClientOnServerOnlyHost(t *testing.T) {
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	f := newFixture(t)
	f.env.Now = func() time.Time { return now }
	put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = \"http://127.0.0.1:1\"\nbank = \"coding-agent::memoire\"\nrole = \"server\"\n", 0o600)
	put(t, filepath.Join(f.env.Dirs.TelemetryDir(), "events-2026-10.jsonl"), unconfirmedEvent(now.Add(-time.Hour), "s1", "conversation:s1"), 0o600)
	r := f.run()
	n := 0
	for _, c := range r.Checks {
		if c.ID == "replace-unconfirmed" {
			n++
		}
	}
	if c := check(t, r, "replace-unconfirmed"); n != 1 || c.Status != Info || c.Summary != "not a client: server-only host" {
		t.Errorf("%d check(s), %+v", n, c)
	}
}

// Only a dead owner's lock is reported; a held one is not.
func TestCheckLocks(t *testing.T) {
	d := paths.Dirs{State: t.TempDir()}
	if c := checkLocks(d); c.Status != OK {
		t.Errorf("no locks dir: %+v", c)
	}
	l, err := state.TryAcquire(filepath.Join(d.LocksDir(), "job-tick.lock"), "jobs tick")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Release() }()
	if c := checkLocks(d); c.Status != OK {
		t.Errorf("a live lock: %+v", c)
	}
	put(t, filepath.Join(d.LocksDir(), "job-backfill.lock"), `{"pid":999999,"command":"retain backfill","since":"2026-10-25T03:00:00Z"}`, 0o600)
	if c := checkLocks(d); c.Status != Warn || !strings.Contains(c.Detail, "job-backfill.lock (retain backfill, pid 999999)") || strings.Contains(c.Detail, "job-tick") {
		t.Errorf("a stale lock: %+v", c)
	}
}

// The newest backup's age: none or over 2 days warns (jobs maintain logs
// its run even when the backup in it fails); backups off is information.
func TestCheckBackupAge(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	if c := checkBackup(f.env, now); c.Status != Info || !strings.Contains(c.Summary, "no backsight config") {
		t.Errorf("no config: %+v", c)
	}
	dir := filepath.Join(f.home, "bk")
	put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = \"http://127.0.0.1:1\"\n[backup]\ndir = "+testtool.TOMLStr(dir)+"\n", 0o600)
	if c := checkBackup(f.env, now); c.Status != Warn || !strings.Contains(c.Summary, "no backup in") {
		t.Errorf("none: %+v", c)
	}
	put(t, filepath.Join(dir, backup.Name(now.Add(-72*time.Hour))), "x", 0o600)
	if c := checkBackup(f.env, now); c.Status != Warn || !strings.Contains(c.Summary, "last backup 3 days ago") || !strings.Contains(c.Fix, "backup create") {
		t.Errorf("3 days: %+v", c)
	}
	put(t, filepath.Join(dir, backup.Name(now.Add(-47*time.Hour))), "x", 0o600)
	if c := checkBackup(f.env, now); c.Status != OK || !strings.Contains(c.Summary, "2026-10-23 13:00 UTC, 2 kept") {
		t.Errorf("47 h: %+v", c)
	}
	put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = \"http://127.0.0.1:1\"\n[backup]\nenabled = false\n", 0o600)
	if c := checkBackup(f.env, now); c.Status != Info || !strings.Contains(c.Summary, "backups are off") {
		t.Errorf("off: %+v", c)
	}
}

// A client's memory is on the server's host, which backs it up: no
// archive here, or old ones from before connect, is information, never a
// warning whose fix (backup create) a client refuses.
func TestCheckBackupOnAClient(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	dir := filepath.Join(f.home, "bk")
	put(t, f.env.Dirs.ConfigFile(), "[server]\nmode = \"remote\"\nurl = \"http://192.168.1.20:8888\"\n[backup]\ndir = "+testtool.TOMLStr(dir)+"\n", 0o600)
	want := "backups are made on the server's host (backsight backup create there)"
	if c := checkBackup(f.env, now); c.Status != Info || c.Summary != want || c.Fix != "" {
		t.Errorf("none: %+v", c)
	}
	put(t, filepath.Join(dir, backup.Name(now.Add(-30*24*time.Hour))), "x", 0o600)
	if c := checkBackup(f.env, now); c.Status != Info || c.Summary != want || c.Fix != "" {
		t.Errorf("an old archive of its own server: %+v", c)
	}
}

// archive writes a backup and its sidecar, encrypted for recipients.
func archive(t *testing.T, dir string, at time.Time, recipients ...string) {
	t.Helper()
	p := filepath.Join(dir, backup.Name(at))
	put(t, p, "x", 0o600)
	raw, _ := json.Marshal(backup.Manifest{Format: 1, CreatedAt: at, Bank: "claude-memory", Recipients: recipients})
	put(t, p+".json", string(raw), 0o600)
}

// After a reinstall, the archives of the previous install were made for a
// backup key this machine no longer has: they are not this install's
// backups, and doctor says so instead of ok.
func TestCheckBackupCountsOnlyArchivesThisMachineCanRead(t *testing.T) {
	f := newFixture(t)
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	dir := filepath.Join(f.home, "bk")
	put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = \"http://127.0.0.1:1\"\n[backup]\ndir = "+testtool.TOMLStr(dir)+"\n", 0o600)
	old, _ := age.GenerateX25519Identity() //nolint:staticcheck // a previous install's key, from before decision 0097
	mine, _ := age.GenerateHybridIdentity()
	archive(t, dir, now.Add(-2*time.Hour), old.Recipient().String())

	// No identity at all (purged with the previous install).
	c := checkBackup(f.env, now)
	if c.Status != Warn || !strings.Contains(c.Summary, "no backup of this install") || !strings.Contains(c.Detail, "1 archive(s)") || !strings.Contains(c.Fix, "backup create") {
		t.Errorf("no identity: %+v", c)
	}
	// A new identity: the old archive is still not readable here.
	put(t, f.env.Dirs.SecretsFile(), "backup_identity = "+testtool.TOMLStr(mine.String())+"\n", 0o600)
	if c := checkBackup(f.env, now); c.Status != Warn || !strings.Contains(c.Summary, "no backup of this install") {
		t.Errorf("another identity: %+v", c)
	}
	// This machine's first backup counts; the old one is named apart.
	archive(t, dir, now.Add(-1*time.Hour), mine.Recipient().String())
	c = checkBackup(f.env, now)
	if c.Status != OK || !strings.Contains(c.Summary, "2026-10-25 11:00 UTC, 1 kept") || !strings.Contains(c.Detail, "1 archive(s)") {
		t.Errorf("one of ours: %+v", c)
	}
	// The old key kept after the current one (a rotation, or an import of
	// both): the archive made for it is this install's again.
	put(t, f.env.Dirs.SecretsFile(), "backup_identity = "+testtool.TOMLStr(mine.String()+"\n"+old.String())+"\n", 0o600)
	if c := checkBackup(f.env, now); c.Status != OK || !strings.Contains(c.Summary, "11:00 UTC, 2 kept") || c.Detail != "" {
		t.Errorf("both keys: %+v", c)
	}
	// A configured recipient (the identity kept elsewhere) is this install's.
	other, _ := age.GenerateHybridIdentity()
	archive(t, dir, now.Add(-30*time.Minute), other.Recipient().String())
	put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = \"http://127.0.0.1:1\"\n[backup]\ndir = "+testtool.TOMLStr(dir)+"\nrecipient = \""+other.Recipient().String()+"\"\n", 0o600)
	if c := checkBackup(f.env, now); c.Status != OK || !strings.Contains(c.Summary, "11:30 UTC, 3 kept") {
		t.Errorf("configured recipient: %+v", c)
	}
}

// backup-key warns when the next archive would be encrypted to a key that
// is not post-quantum: an X25519 backup_identity (fix: rotate) or a classic
// backup.recipient; ok once it is post-quantum; information when there is
// nothing to judge. It never quotes a key.
func TestCheckBackupKey(t *testing.T) {
	pq, _ := age.GenerateHybridIdentity()
	old, _ := age.GenerateX25519Identity() //nolint:staticcheck // an install's key from before decision 0097
	const ssh = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHsKLqeplhpW+uObz5dvMgjz1OxfM/XXUB+VHtZ6isGN"
	for _, c := range []struct {
		name, config, identity string
		status                 Status
		summary, fix           string
	}{
		{"no config", "", "", Info, "skipped", ""},
		{"backups off", "[backup]\nenabled = false\n", old.String(), Info, "backups are off", ""},
		{"client of a shared server", "[server]\nmode = \"remote\"\nurl = \"http://192.168.1.20:8888\"\n", old.String(), Info, "server's host", ""},
		{"no key yet", "[server]\nurl = \"http://127.0.0.1:1\"\n", "", Info, "post-quantum", ""},
		{"X25519 identity", "[server]\nurl = \"http://127.0.0.1:1\"\n", old.String(), Warn, "not post-quantum", "backsight backup identity rotate"},
		{"post-quantum identity", "[server]\nurl = \"http://127.0.0.1:1\"\n", pq.String(), OK, "post-quantum", ""},
		{"rotated", "[server]\nurl = \"http://127.0.0.1:1\"\n", pq.String() + "\n" + old.String(), OK, "1 older key", ""},
		{"unreadable identity", "[server]\nurl = \"http://127.0.0.1:1\"\n", "AGE-SECRET-KEY-1NOTAKEY", Warn, "cannot be read", "backup identity import"},
		{"classic age1 recipient", "[backup]\nrecipient = \"" + old.Recipient().String() + "\"\n", pq.String(), Warn, "1 recipient", "age1pq1"},
		{"SSH recipient", "[backup]\nrecipient = \"" + ssh + "\"\n", "", Warn, "1 recipient", "age1pq1"},
		{"mixed recipients", "[backup]\nrecipient = \"" + pq.Recipient().String() + "," + ssh + "\"\n", pq.String(), Error, "every backup is refused", "only the post-quantum"},
		{"post-quantum recipient", "[backup]\nrecipient = \"" + pq.Recipient().String() + "\"\n", old.String(), OK, "post-quantum", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			if c.config != "" {
				put(t, f.env.Dirs.ConfigFile(), c.config, 0o600)
			}
			if c.identity != "" {
				put(t, f.env.Dirs.SecretsFile(), "backup_identity = "+testtool.TOMLStr(c.identity)+"\n", 0o600)
			}
			got := checkBackupKey(f.env)
			if got.ID != "backup-key" || got.Status != c.status || !strings.Contains(got.Summary, c.summary) || !strings.Contains(got.Fix, c.fix) || (c.fix == "") != (got.Fix == "") {
				t.Errorf("%+v", got)
			}
			if all := got.Summary + got.Detail + got.Fix; strings.Contains(all, "AGE-SECRET-KEY") || strings.Contains(all, pq.Recipient().String()[:60]) {
				t.Errorf("quotes a key: %+v", got)
			}
		})
	}
}

// With backsight's own config, a bank whose settings lost backsight's
// template warns with the fix; the reference install's bank is not judged.
func TestCheckBankConfigDrift(t *testing.T) {
	f := newFixture(t)
	srv := fakeServerWith(t, map[string]reply{"/v1/default/banks/coding-agent%3A%3Amemoire/config": {200, `{"config":{},"overrides":{"enable_observations":false}}`}})
	put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = "+testtool.TOMLStr(srv.URL)+"\nbank = \"coding-agent::memoire\"\n", 0o600)
	put(t, f.env.Dirs.SecretsFile(), "api_key = \"fakevalue\"\n", 0o600)
	c := check(t, f.run(), "bank-config")
	if c.Status != Warn || !strings.Contains(c.Detail, "enable_observations") || !strings.Contains(c.Fix, "backsight bank apply") {
		t.Errorf("%+v", c)
	}
	g := newFixture(t)
	g.reference(srv.URL)
	for _, c := range g.run().Checks {
		if c.ID == "bank-config" {
			t.Errorf("reference bank judged: %+v", c)
		}
	}
}

// overridesOf is the overrides answer of a bank holding config.
func overridesOf(t *testing.T, config map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	return `{"config":{},"overrides":` + string(raw) + `}`
}

// The bank-config check tells an older backsight template (the bank holds
// the one recorded as applied: bank apply) from a change made on the
// server (bank apply --force, which overwrites those edits), and says
// when it cannot tell (M5 review rules).
func TestCheckBankConfigTellsAnOlderTemplateFromAServerChange(t *testing.T) {
	current := server.Current("")
	older := server.Current("")
	strategies := older.Config["retain_strategies"].(map[string]any)
	delete(strategies, "subagent") // the template before 0071 C5
	edited := server.Current("")
	edited.Config["enable_observations"] = false
	olderEdited := server.Current("")
	delete(olderEdited.Config["retain_strategies"].(map[string]any), "subagent")
	olderEdited.Config["retain_mission"] = "the user's own"
	for _, tc := range []struct {
		name     string
		bank     map[string]any // what the server holds
		recorded string         // state.json's hash
		record   *server.Template
		status   Status
		summary  string
		fix      string
		notFix   string
	}{
		{"current, recorded", current.Config, current.Hash(), &current, OK, "match", "", ""},
		{"current, not recorded", current.Config, "", nil, Warn, "not recorded as applied", "backsight bank apply (records it)", "--force"},
		{"older template", older.Config, older.Hash(), &older, Warn, "an older backsight template", "backsight bank apply (sends", "--force"},
		{"changed on the server", edited.Config, current.Hash(), &current, Warn, "changed on the server", "bank apply --force (puts backsight's values back: it overwrites the edits", ""},
		{"older template changed on the server", olderEdited.Config, older.Hash(), &older, Warn, "changed on the server", "bank apply --force", ""},
		{"no record", older.Config, older.Hash(), nil, Warn, "an older backsight template, or a change made on the server", "it also overwrites any edit", "--force"},
		{"another template's record", older.Config, older.Hash(), &current, Warn, "or a change made on the server", "backsight bank apply", "--force"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			srv := fakeServerWith(t, map[string]reply{"/v1/default/banks/coding-agent%3A%3Amemoire/config": {200, overridesOf(t, tc.bank)}})
			put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = "+testtool.TOMLStr(srv.URL)+"\nbank = \"coding-agent::memoire\"\n", 0o600)
			put(t, f.env.Dirs.SecretsFile(), "api_key = \"fakevalue\"\n", 0o600)
			if err := state.Save(f.env.Dirs.StateFile(), state.State{SchemaVersion: state.SchemaVersion, BankConfigHash: tc.recorded}); err != nil {
				t.Fatal(err)
			}
			if tc.record != nil {
				raw, _ := json.Marshal(tc.record)
				put(t, f.env.Dirs.BankTemplateFile(), string(raw), 0o600)
			}
			c := check(t, f.run(), "bank-config")
			if c.Status != tc.status || !strings.Contains(c.Summary, tc.summary) || !strings.Contains(c.Fix, tc.fix) || (tc.notFix != "" && strings.Contains(c.Fix, tc.notFix)) {
				t.Errorf("%+v", c)
			}
		})
	}
}

// server.timezone is part of the template the bank should hold: the
// zone applied matches, a zone changed on the server warns, and a key set
// since the last bank apply asks for one (the recorded template holds).
func TestCheckBankConfigWithAZone(t *testing.T) {
	paris, none := server.Current("Europe/Paris"), server.Current("")
	tokyo := server.Current("Europe/Paris")
	tokyo.Config["default_timezone"] = "Asia/Tokyo"
	for _, tc := range []struct {
		name     string
		bank     map[string]any
		recorded server.Template
		status   Status
		summary  string
	}{
		{"applied", paris.Config, paris, OK, "match"},
		{"changed on the server", tokyo.Config, paris, Warn, "changed on the server"},
		{"key set since the last apply", none.Config, none, Warn, "an older backsight template"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			srv := fakeServerWith(t, map[string]reply{"/v1/default/banks/coding-agent%3A%3Amemoire/config": {200, overridesOf(t, tc.bank)}})
			put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = "+testtool.TOMLStr(srv.URL)+"\nbank = \"coding-agent::memoire\"\ntimezone = \"Europe/Paris\"\n", 0o600)
			put(t, f.env.Dirs.SecretsFile(), "api_key = \"fakevalue\"\n", 0o600)
			if err := state.Save(f.env.Dirs.StateFile(), state.State{SchemaVersion: state.SchemaVersion, BankConfigHash: tc.recorded.Hash()}); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(tc.recorded)
			put(t, f.env.Dirs.BankTemplateFile(), string(raw), 0o600)
			c := check(t, f.run(), "bank-config")
			if c.Status != tc.status || !strings.Contains(c.Summary, tc.summary) {
				t.Errorf("%+v", c)
			}
			if tc.status == Warn && !strings.Contains(c.Detail, "default_timezone") {
				t.Errorf("the zone is not named: %+v", c)
			}
		})
	}
}

// On a client of a shared server the bank's settings are its host's: the
// check is info, says how they compare with this backsight's template,
// and its fix runs on the host. Nothing local (the recorded hash) counts.
func TestBankConfigOnAClientIsInfo(t *testing.T) {
	current, edited := server.Current(""), server.Current("")
	edited.Config["enable_observations"] = false
	for _, tc := range []struct {
		name   string
		bank   map[string]any
		detail string
		fix    string
	}{
		{"same template", current.Config, "bank settings match backsight's template", ""},
		{"another template", edited.Config, "enable_observations", "on the server's host: backsight bank apply"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			srv := fakeServerWith(t, map[string]reply{"/v1/default/banks/coding-agent%3A%3Amemoire/config": {200, overridesOf(t, tc.bank)}})
			put(t, f.env.Dirs.ConfigFile(), "[server]\nmode = \"remote\"\nurl = "+testtool.TOMLStr(srv.URL)+"\nbank = \"coding-agent::memoire\"\n", 0o600)
			put(t, f.env.Dirs.SecretsFile(), "api_key = \"fakevalue\"\n", 0o600)
			c := check(t, f.run(), "bank-config")
			if c.Status != Info || !strings.Contains(c.Summary, "the server's host") || !strings.Contains(c.Detail, tc.detail) || c.Fix != tc.fix {
				t.Errorf("%+v", c)
			}
		})
	}
}

// A client behind the bank's restore epoch warns with the fix (its cursors
// may hold as sent what the restore lost); on the same epoch it is ok, and
// an unreachable server skips the check.
func TestCheckRestoreEpoch(t *testing.T) {
	epochPath := "/v1/default/banks/coding-agent%3A%3Amemoire-control/documents/backsight%3Aepoch"
	srv := fakeServerWith(t, map[string]reply{epochPath: {200, `{"id":"backsight:epoch","document_metadata":{"epoch":"2","restored_at":"2026-10-25T10:00:00Z","backup_created_at":"2026-10-25T03:00:00Z"}}`}})
	f := newFixture(t)
	put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = "+testtool.TOMLStr(srv.URL)+"\nbank = \"coding-agent::memoire\"\n", 0o600)
	put(t, f.env.Dirs.SecretsFile(), "api_key = \"fakevalue\"\n", 0o600)
	c := check(t, f.run(), "restore-epoch")
	if c.Status != Warn || !strings.Contains(c.Summary, "client on an old restore epoch") || !strings.Contains(c.Summary, "epoch 2") || c.Fix != "backsight jobs tick" {
		t.Errorf("behind: %+v", c)
	}
	if err := state.Save(f.env.Dirs.StateFile(), state.State{SchemaVersion: state.SchemaVersion,
		RestoreEpoch: &state.RestoreEpoch{Bank: "coding-agent::memoire", Epoch: 2}}); err != nil {
		t.Fatal(err)
	}
	expect(t, check(t, f.run(), "restore-epoch"), OK, "epoch 2")
	// The same number from another restore (a host restored elsewhere
	// from an older archive): not reconciled yet.
	if err := state.Save(f.env.Dirs.StateFile(), state.State{SchemaVersion: state.SchemaVersion,
		RestoreEpoch: &state.RestoreEpoch{Bank: "coding-agent::memoire", Epoch: 2, RestoredAt: time.Date(2026, 10, 24, 10, 0, 0, 0, time.UTC)}}); err != nil {
		t.Fatal(err)
	}
	if c := check(t, f.run(), "restore-epoch"); c.Status != Warn || !strings.Contains(c.Summary, "restored again") || c.Fix != "backsight jobs tick" {
		t.Errorf("another restore: %+v", c)
	}

	g := newFixture(t) // no epoch document: epoch 0, which a new client is on
	put(t, g.env.Dirs.ConfigFile(), "[server]\nurl = \""+fakeServer(t).URL+"\"\nbank = \"coding-agent::memoire\"\n", 0o600)
	put(t, g.env.Dirs.SecretsFile(), "api_key = \"fakevalue\"\n", 0o600)
	expect(t, check(t, g.run(), "restore-epoch"), OK, "epoch 0")

	put(t, g.env.Dirs.ConfigFile(), "[server]\nurl = \"http://127.0.0.1:1\"\nbank = \"coding-agent::memoire\"\n", 0o600)
	expect(t, check(t, g.run(), "restore-epoch"), Info, "skipped")
}

// A server-only host runs no Claude Code: the client checks say so, the
// server's own checks run as on any host.
func TestServerOnlyHostSkipsTheClientChecks(t *testing.T) {
	f := newFixture(t)
	srv := fakeServer(t)
	put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = "+testtool.TOMLStr(srv.URL)+"\nbank = \"coding-agent::memoire\"\nrole = \"server\"\n", 0o600)
	put(t, f.env.Dirs.SecretsFile(), "api_key = \"fakevalue\"\n", 0o600)
	f.env.ClaudePlugins = func(string) ([]byte, error) {
		t.Error("doctor asked Claude Code on a server-only host")
		return nil, errors.New("no claude")
	}
	f.env.Scheduler = func() (SchedulerEntries, error) { return SchedulerEntries{Installed: true, Kind: "systemd"}, nil }
	r := f.run()
	seen := map[string]int{}
	for _, c := range r.Checks {
		seen[c.ID]++
	}
	for _, id := range append([]string{"client", "retention", "reference", "usage"}, ClientChecks...) {
		c := check(t, r, id)
		expect(t, c, Info, "not a client: server-only host")
		if seen[id] != 1 {
			t.Errorf("%s reported %d times", id, seen[id])
		}
	}
	expect(t, check(t, r, "server"), OK, "config")
	expect(t, check(t, r, "scheduler"), OK, "systemd entries match")
	for _, id := range []string{"backup", "pending-restore", "bank"} {
		if c := check(t, r, id); strings.Contains(c.Summary, "not a client") {
			t.Errorf("%s is a server check, reported %+v", id, c)
		}
	}
}

const serverIDPath = "/v1/default/banks/coding-agent%3A%3Amemoire-control/documents/backsight%3Aserver"

// boundClient is a client of srv that joined server id.
func boundClient(t *testing.T, srv *httptest.Server, mode, id string) *fixture {
	f := newFixture(t)
	put(t, f.env.Dirs.ConfigFile(), "[server]\nmode = "+testtool.TOMLStr(mode)+"\nurl = "+testtool.TOMLStr(srv.URL)+"\nbank = \"coding-agent::memoire\"\n", 0o600)
	put(t, f.env.Dirs.SecretsFile(), "api_key = \"fakevalue\"\n", 0o600)
	if id != "" {
		if err := state.Save(f.env.Dirs.StateFile(), state.State{SchemaVersion: state.SchemaVersion,
			RemoteServer: &state.RemoteServer{ID: id, URL: srv.URL}}); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// A client whose address answers with another server's id, or a server
// with none, is in error: it sends nothing until connect runs again.
func TestServerIDMismatchIsAnError(t *testing.T) {
	srv := fakeServerWith(t, map[string]reply{serverIDPath: {200, `{"id":"backsight:server","document_metadata":{"server_id":"b"}}`}})
	c := check(t, boundClient(t, srv, "remote", "a").run(), "server-id")
	if c.Status != Error || !strings.Contains(c.Summary, "server b") || !strings.Contains(c.Summary, "joined a") ||
		c.Fix != "backsight connect --token-file FILE with a token from the server now at "+srv.URL+" (backsight server token there)" {
		t.Errorf("another id: %+v", c)
	}
	expect(t, check(t, boundClient(t, srv, "remote", "b").run(), "server-id"), OK, "server b")
	expect(t, check(t, boundClient(t, fakeServer(t), "remote", "a").run(), "server-id"), Error, "server none")
}

// Only a client bound to a server checks its id: an install before
// connect has no binding, and a machine running its own server is not
// bound to one.
func TestServerIDCheckOnlyOnABoundClient(t *testing.T) {
	srv := fakeServerWith(t, map[string]reply{serverIDPath: {200, `{"id":"backsight:server","document_metadata":{"server_id":"b"}}`}})
	for name, f := range map[string]*fixture{
		"remote, no binding": boundClient(t, srv, "remote", ""),
		"local, bound":       boundClient(t, srv, "local", "a"),
	} {
		for _, c := range f.run().Checks {
			if c.ID == "server-id" {
				t.Errorf("%s: %+v", name, c)
			}
		}
	}
}

// reachURL: a server that does not answer.
const reachURL = "http://127.0.0.1:1"

// reachingClient is a client of reachURL whose server last answered at
// lastOK and has failed since failing (zero: it answers), with one queued
// note and two sessions kept for the next tick.
func reachingClient(t *testing.T, now, lastOK, failing time.Time) *fixture {
	f := newFixture(t)
	f.env.Now = func() time.Time { return now }
	put(t, f.env.Dirs.ConfigFile(), "[server]\nmode = \"remote\"\nurl = "+testtool.TOMLStr(reachURL)+"\nbank = \"coding-agent::memoire\"\n", 0o600)
	put(t, f.env.Dirs.SecretsFile(), "api_key = \"fakevalue\"\n", 0o600)
	put(t, filepath.Join(f.env.Dirs.OutboxDir(), "notes.jsonl"), `{"operation_id":"a","content":"x"}`+"\n", 0o600)
	state.RecordReach(f.env.Dirs, true, lastOK)
	if !failing.IsZero() {
		state.RecordReach(f.env.Dirs, false, failing)
	}
	state.RecordWaiting(f.env.Dirs, []string{"s1", "s2"})
	return f
}

// server-reach says when the server last answered and what waits on this
// PC; a silence over an hour warns, with where to look. Never an error:
// the server check carries a live failure.
func TestServerReachWarnsAfterAnHour(t *testing.T) {
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	c := check(t, reachingClient(t, now, now.Add(-3*time.Hour), now.Add(-59*time.Minute)).run(), "server-reach")
	want := "last answer 2026-10-28 09:00 UTC; breaker closed; 1 note(s) queued; 2 session(s) waiting"
	if c.Status != Info || c.Summary != want || c.Fix != "" {
		t.Errorf("59 min: %+v", c)
	}
	f := reachingClient(t, now, now.Add(-3*time.Hour), now.Add(-61*time.Minute))
	put(t, filepath.Join(f.env.Dirs.State, "breaker.json"), `{"open_until":"2026-10-28T12:05:00Z"}`, 0o600)
	c = check(t, f.run(), "server-reach")
	want = "last answer 2026-10-28 09:00 UTC; breaker open until 2026-10-28 12:05 UTC; 1 note(s) queued; 2 session(s) waiting"
	if c.Status != Warn || c.Summary != want ||
		c.Fix != "the server at "+reachURL+" has not answered since 2026-10-28 10:59 UTC: check it on its host (backsight server status there) or the network; nothing is lost" {
		t.Errorf("61 min: %+v", c)
	}
	c = check(t, reachingClient(t, now, now.Add(-5*time.Minute), time.Time{}).run(), "server-reach")
	if c.Status != Info || !strings.HasPrefix(c.Summary, "last answer 2026-10-28 11:55 UTC; breaker closed;") {
		t.Errorf("answering: %+v", c)
	}
}

// A server that answers doctor now is not reported silent, whatever the
// record says until the next recall or tick catches up.
func TestServerReachAnswersNowAfterASilence(t *testing.T) {
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	f := reachingClient(t, now, now.Add(-3*time.Hour), now.Add(-2*time.Hour))
	put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = \""+fakeServer(t).URL+"\"\nbank = \"coding-agent::memoire\"\n", 0o600)
	r := f.run()
	expect(t, check(t, r, "server"), OK, "Hindsight")
	c := check(t, r, "server-reach")
	if c.Status != Info || c.Fix != "" ||
		c.Summary != "last answer now; it was silent from 2026-10-28 10:00 UTC; breaker closed; 1 note(s) queued; 2 session(s) waiting" {
		t.Errorf("answers now: %+v", c)
	}
}

// A server-only host runs no hooks: its reach is not a client's.
func TestServerReachIsNotAClientCheckOnAServerOnlyHost(t *testing.T) {
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	f := reachingClient(t, now, now.Add(-3*time.Hour), now.Add(-2*time.Hour))
	put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = \"http://127.0.0.1:1\"\nbank = \"coding-agent::memoire\"\nrole = \"server\"\n", 0o600)
	r := f.run()
	n := 0
	for _, c := range r.Checks {
		if c.ID == "server-reach" {
			n++
		}
	}
	if c := check(t, r, "server-reach"); n != 1 || c.Status != Info || c.Summary != "not a client: server-only host" {
		t.Errorf("%d server-reach check(s), %+v", n, c)
	}
}

// A client compares its server's Hindsight version with its pin and warns
// on a skew, naming the fix; a PC running its own server has no skew.
func TestVersionSkewOnlyOnAClient(t *testing.T) {
	srv := fakeServerWith(t, map[string]reply{"/version": {200, `{"api_version":"1.4.0"}`}})
	c := check(t, boundClient(t, srv, "remote", "").run(), "version-skew")
	if c.Status != Warn || c.Summary != "server runs Hindsight 1.4.0, this backsight pins "+server.PinnedVersion() ||
		!strings.Contains(c.Fix, "update apply") {
		t.Errorf("remote: %+v", c)
	}
	for _, ch := range boundClient(t, srv, "local", "").run().Checks {
		if ch.ID == "version-skew" {
			t.Errorf("local: %+v", ch)
		}
	}
}

// tailnetServer points the server check at a tailnet-looking address that
// a loopback fake answers, whatever this machine's interfaces are.
func tailnetServer(t *testing.T, overrides map[string]reply) string {
	srv := fakeServerWith(t, overrides)
	old := serverClient
	serverClient = func(_, token string, timeout time.Duration) (*hindsight.Client, error) {
		return hindsight.New(srv.URL, token, timeout)
	}
	t.Cleanup(func() { serverClient = old })
	return "http://100.101.1.2:8888"
}

// A tailnet server answers with Info (WireGuard encrypts the key): that is
// still an answer, so a record of an old silence does not warn.
func TestServerReachCountsATailnetAnswer(t *testing.T) {
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	f := reachingClient(t, now, now.Add(-3*time.Hour), now.Add(-2*time.Hour))
	put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = "+testtool.TOMLStr(tailnetServer(t, nil))+"\nbank = \"coding-agent::memoire\"\n", 0o600)
	r := f.run()
	expect(t, check(t, r, "server"), Info, "Hindsight")
	c := check(t, r, "server-reach")
	if c.Status == Warn || c.Fix != "" || !strings.Contains(c.Summary, "last answer now; it was silent from 2026-10-28 10:00 UTC") {
		t.Errorf("tailnet answers now: %+v", c)
	}
}

// No server configured is Info too, but nothing answered: server-reach
// keeps its outcome (skipped, no backsight config) and never says "now".
func TestServerReachWithoutAServerIsNotAnAnswer(t *testing.T) {
	now := time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	f := reachingClient(t, now, now.Add(-3*time.Hour), now.Add(-2*time.Hour))
	if err := os.Remove(f.env.Dirs.ConfigFile()); err != nil {
		t.Fatal(err)
	}
	r := f.run()
	expect(t, check(t, r, "server"), Info, "no server")
	expect(t, check(t, r, "server-reach"), Info, "skipped: no backsight config")
}

// A tailnet server that answers while its bank does not: the checks that
// need the bank say so, not "no server".
func TestSkipReasonTailnetServerAnswering(t *testing.T) {
	url := tailnetServer(t, map[string]reply{"/v1/default/banks": {500, `{}`}})
	f := newFixture(t)
	f.reference(url)
	r := f.run()
	expect(t, check(t, r, "server"), Info, "Hindsight")
	expect(t, check(t, r, "bank"), Error, "cannot list banks")
	expect(t, check(t, r, "untagged"), Info, "skipped: bank not usable")
	if got := skipReason(check(t, r, "server")); got != "bank not usable" {
		t.Errorf("skipReason = %q", got)
	}
	if got := skipReason(Check{Status: Info}); got != "no server" {
		t.Errorf("no server: %q", got)
	}
}

// opsServer answers like fakeHandler, with failed operations in the stats
// and the latest failed and completed retain ("" for none).
func opsServer(t *testing.T, failedAt, completedAt string) *httptest.Server {
	next := fakeHandler(map[string]reply{statsPath: {200, `{"total_nodes":3,"failed_operations":1748}`}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/v1/default/banks/coding-agent%3A%3Amemoire/operations" || r.URL.Query().Get("type") != "retain" {
			next.ServeHTTP(w, r)
			return
		}
		at := map[string]string{"failed": failedAt, "completed": completedAt}[r.URL.Query().Get("status")]
		if at == "" {
			_, _ = w.Write([]byte(`{"total":0,"operations":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"total":1,"operations":[{"id":"op","operation_type":"retain","status":"` + r.URL.Query().Get("status") + `","created_at":"` + at + `","updated_at":"` + at + `"}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// listServer answers like opsServer, with the operations of a status listed
// newest first (the server's order) and paged by limit and offset: failed
// and completed are the finish times of the retains of that status.
func listServer(t *testing.T, failed, completed []string) *httptest.Server {
	next := fakeHandler(map[string]reply{statsPath: {200, `{"total_nodes":3,"failed_operations":1748}`}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/v1/default/banks/coding-agent%3A%3Amemoire/operations" || r.URL.Query().Get("type") != "retain" {
			next.ServeHTTP(w, r)
			return
		}
		status := r.URL.Query().Get("status")
		all := map[string][]string{"failed": failed, "completed": completed}[status]
		off, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		lim, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		page := []string{}
		for i := off; i < len(all) && len(page) < lim; i++ {
			page = append(page, `{"id":"op`+strconv.Itoa(i)+`","operation_type":"retain","status":"`+status+`","created_at":"`+all[i]+`","updated_at":"`+all[i]+`"}`)
		}
		_, _ = w.Write([]byte(`{"total":` + strconv.Itoa(len(all)) + `,"operations":[` + strings.Join(page, ",") + `]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Failed operations say whether extraction fails now (the latest retain
// failed: server llm check names the cause) or failed in the past (a
// retain completed since: the sessions sent meanwhile may be missing);
// "N failed operations" alone says neither (issue 149).
func TestBankSaysWhetherExtractionFailsNow(t *testing.T) {
	f := newFixture(t)
	f.reference(opsServer(t, "2026-11-02T08:00:00Z", "2026-11-01T08:00:00Z").URL)
	c := check(t, f.run(), "bank")
	expect(t, c, Warn, "bank coding-agent::memoire")
	if !strings.Contains(c.Detail, "1748 failed operations") || !strings.Contains(c.Detail, "the latest extraction failed (2026-11-02 08:00 UTC), none succeeded since") ||
		!strings.Contains(c.Fix, "backsight server llm check") || !strings.Contains(c.Fix, "backsight secret set llm_api_key") {
		t.Errorf("failing now: %+v", c)
	}
	f = newFixture(t)
	f.env.Now = func() time.Time { return time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC) }
	f.reference(opsServer(t, "2026-11-01T08:00:00Z", "2026-11-02T08:00:00Z").URL)
	c = check(t, f.run(), "bank")
	expect(t, c, Warn, "bank coding-agent::memoire")
	if !strings.Contains(c.Detail, "the last extraction failed 2026-11-01 08:00 UTC, they succeed again since 2026-11-02 08:00 UTC") ||
		!strings.Contains(c.Fix, "may be missing from memory") || !strings.Contains(c.Fix, "backsight retain resend-failed --plan") || strings.Contains(c.Fix, "llm_api_key") {
		t.Errorf("failed in the past: %+v", c)
	}
}

// "They succeed again since" is the first success after the last failure,
// not the latest success, which moves with every run (issue 182).
func TestBankSinceIsTheFirstSuccessAfterTheLastFailure(t *testing.T) {
	f := newFixture(t)
	f.env.Now = func() time.Time { return time.Date(2026, 11, 4, 16, 0, 0, 0, time.UTC) }
	f.reference(listServer(t, []string{"2026-11-02T08:06:00Z", "2026-11-02T07:00:00Z"},
		[]string{"2026-11-04T15:01:00Z", "2026-11-03T10:00:00Z", "2026-11-02T09:00:00Z", "2026-11-01T08:00:00Z"}).URL)
	c := check(t, f.run(), "bank")
	if !strings.Contains(c.Detail, "they succeed again since 2026-11-02 09:00 UTC") || strings.Contains(c.Detail, "2026-11-04 15:01") {
		t.Errorf("since: %+v", c)
	}
}

// Failed operations older than the stats' 7-day window with extraction
// working again are history: info, with the count and why; younger ones
// stay a warning that says when it clears (issue 182).
func TestBankPastOutageDropsToInfoAfterAWeek(t *testing.T) {
	failed, completed := []string{"2026-11-02T08:06:00Z"}, []string{"2026-11-04T15:01:00Z", "2026-11-02T09:00:00Z"}
	f := newFixture(t)
	f.env.Now = func() time.Time { return time.Date(2026, 11, 9, 8, 7, 0, 0, time.UTC) }
	f.reference(listServer(t, failed, completed).URL)
	c := check(t, f.run(), "bank")
	expect(t, c, Info, "bank coding-agent::memoire")
	if !strings.Contains(c.Detail, "1748 failed operations") || !strings.Contains(c.Detail, "the last extraction failed 2026-11-02 08:06 UTC") ||
		!strings.Contains(c.Detail, "more than 7 days ago") || !strings.Contains(c.Fix, "retain resend-failed --plan") {
		t.Errorf("week after: %+v", c)
	}
	if u := check(t, f.run(), "untagged"); strings.HasPrefix(u.Summary, "skipped") {
		t.Errorf("the bank checks that follow still run: %+v", u)
	}
	f = newFixture(t)
	f.env.Now = func() time.Time { return time.Date(2026, 11, 9, 8, 5, 0, 0, time.UTC) }
	f.reference(listServer(t, failed, completed).URL)
	c = check(t, f.run(), "bank")
	expect(t, c, Warn, "bank coding-agent::memoire")
	if !strings.Contains(c.Detail, "this warning ends on 2026-11-09 08:06 UTC") {
		t.Errorf("inside the week: %+v", c)
	}
}

// A hold of this PC's sends (jobs tick found the provider rejecting the
// key) is an error naming the key and its fix, and saying nothing is lost;
// a hold of another bank is not this one's.
func TestBankReportsTheExtractionHold(t *testing.T) {
	srv := opsServer(t, "2026-11-02T08:00:00Z", "")
	f := newFixture(t)
	put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = "+testtool.TOMLStr(srv.URL)+"\nbank = \"coding-agent::memoire\"\n", 0o600)
	put(t, f.env.Dirs.SecretsFile(), "api_key = \"fakevalue\"\n", 0o600)
	since := time.Date(2026, 11, 2, 8, 15, 0, 0, time.UTC)
	if err := state.SaveExtraction(f.env.Dirs, state.Extraction{Bank: "other", HeldSince: since, KeyRejected: true}); err != nil {
		t.Fatal(err)
	}
	if c := check(t, f.run(), "bank"); c.Status != Warn || strings.Contains(c.Detail, "sending held") {
		t.Errorf("another bank's hold: %+v", c)
	}
	if err := state.SaveExtraction(f.env.Dirs, state.Extraction{Bank: "coding-agent::memoire", HeldSince: since, KeyRejected: true}); err != nil {
		t.Fatal(err)
	}
	c := check(t, f.run(), "bank")
	expect(t, c, Error, "bank coding-agent::memoire")
	if !strings.Contains(c.Detail, "sending held since 2026-11-02 08:15 UTC: the extraction LLM's provider rejects llm_api_key, so sessions and notes wait on this PC") ||
		!strings.Contains(c.Fix, "backsight secret set llm_api_key, then backsight server render and backsight server start") || !strings.Contains(c.Fix, "backsight jobs tick") {
		t.Errorf("held: %+v", c)
	}
}

// Issue #144: doctor reports a Compose project another install owns,
// which every command that changes the server refuses; it changes
// nothing itself.
func TestComposeOwnerCheck(t *testing.T) {
	f := newFixture(t)
	put(t, f.env.Dirs.ConfigFile(), "[server]\nurl = \"http://127.0.0.1:1\"\n", 0o600)
	other := filepath.Join(t.TempDir(), "other", "data", "server")
	f.env.ComposeOwner = func(context.Context) error {
		return &server.ForeignProjectError{Project: "backsight", Dir: "/mine", Other: other}
	}
	c := check(t, f.run(), "compose-owner")
	expect(t, c, Error, "another backsight install")
	if !strings.Contains(c.Summary+c.Detail, other) || !strings.Contains(c.Fix, "server.project") || !strings.Contains(c.Fix, filepath.Join(other, "compose.yaml")) {
		t.Errorf("foreign: %+v", c)
	}
	f.env.ComposeOwner = func(context.Context) error { return nil }
	expect(t, check(t, f.run(), "compose-owner"), OK, "this install")
	// Docker down: the docker check says so; this one cannot tell.
	f.env.ComposeOwner = func(context.Context) error { return errors.New("Cannot connect to the Docker daemon") }
	expect(t, check(t, f.run(), "compose-owner"), Info, "cannot")
	// Not asked on a remote or native install.
	for _, cfg := range []string{"[server]\nmode = \"remote\"\nurl = \"http://10.0.0.2:8888\"\n", "[server]\nruntime = \"native\"\nurl = \"http://127.0.0.1:1\"\n"} {
		put(t, f.env.Dirs.ConfigFile(), cfg, 0o600)
		for _, got := range f.run().Checks {
			if got.ID == "compose-owner" {
				t.Errorf("%q: %+v", cfg, got)
			}
		}
	}
}

// OnCheck hears every check the report holds, in its order, as Run
// records it: doctor streams them at a terminal (issue 270).
func TestOnCheckHearsEachCheckAsItIsRecorded(t *testing.T) {
	f := newFixture(t)
	var heard []Check
	f.env.Docker = func(context.Context) (string, error) {
		// The docker probe runs after the config check was recorded.
		if len(heard) == 0 || heard[0].ID != "config" {
			t.Errorf("config not heard before the docker probe: %+v", heard)
		}
		return "28.1.1", nil
	}
	f.env.OnCheck = func(c Check) { heard = append(heard, c) }
	r := f.run()
	if len(heard) != len(r.Checks) || len(heard) < 10 {
		t.Fatalf("heard %d checks, the report has %d", len(heard), len(r.Checks))
	}
	for i := range heard {
		if heard[i].ID != r.Checks[i].ID || heard[i].Status != r.Checks[i].Status || heard[i].Summary != r.Checks[i].Summary {
			t.Errorf("check %d: heard %s, the report has %s", i, heard[i].ID, r.Checks[i].ID)
		}
	}
}
