//go:build sandbox

package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/recall"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/temporalset"
)

// temporalMarker owns the scratch bank of the temporal set.
var temporalMarker = retain.Marker{Name: "backsight temporal set", IDPrefix: "temporal:"}

// stableIDs serves the server at upstream with each recall hit's id
// replaced by a hash of its document id: the client orders hits of equal
// score by id, which the server draws at random, so without it a tie
// would fall either way from one run to the next. The order the hash gives
// is one fixed draw, the same on every run.
func stableIDs(t *testing.T, upstream string) string {
	t.Helper()
	u, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	p := httputil.NewSingleHostReverseProxy(u)
	direct := p.Director
	p.Director = func(r *http.Request) {
		direct(r)
		r.Header.Del("Accept-Encoding") // a body to rewrite, not gzip
	}
	p.ModifyResponse = func(resp *http.Response) error {
		if !strings.HasSuffix(resp.Request.URL.Path, "/memories/recall") || resp.StatusCode != http.StatusOK {
			return nil
		}
		raw, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return err
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			return err
		}
		results, _ := body["results"].([]any)
		for _, r := range results {
			if hit, ok := r.(map[string]any); ok {
				doc, _ := hit["document_id"].(string)
				sum := sha256.Sum256([]byte(doc))
				hit["id"] = hex.EncodeToString(sum[:8])
			}
		}
		out, err := json.Marshal(body)
		if err != nil {
			return err
		}
		resp.Body = io.NopCloser(bytes.NewReader(out))
		resp.ContentLength = int64(len(out))
		resp.Header.Set("Content-Length", strconv.Itoa(len(out)))
		return nil
	}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return srv.URL
}

// temporalBank seeds a scratch bank with the temporal set on the pinned
// server: each statement retained verbatim (chunks: no LLM, so the bank
// is the same on every run), with its date, its kind and the project's
// tag. It returns the bank, a client whose recall ids are fixed
// (stableIDs), and the sandbox's config.
func temporalBank(t *testing.T) (string, *hindsight.Client, config.Config) {
	t.Helper()
	cl, cfg, _ := setup(t)
	ctx := context.Background()
	bank := "sbx-temporal-" + suffix(t)
	t.Cleanup(func() { _ = cl.DeleteBank(context.Background(), bank) })
	if _, err := retain.QuietBank(ctx, cl, bank, temporalMarker, "the replay gate's temporal set; no memory."); err != nil {
		t.Fatal(err)
	}
	var items []hindsight.RetainItem
	add := func(id string, m temporalset.Memory, kind string) {
		ts := m.At
		items = append(items, hindsight.RetainItem{Content: m.Text, DocumentID: "temporal:" + id, Timestamp: &ts,
			Tags: []string{"project:" + temporalset.Project, "kind:" + kind, "source:note"}})
	}
	for _, c := range temporalset.Cases() {
		for i, m := range c.Superseded {
			add(fmt.Sprintf("%s:old%d", c.ID, i), m, c.Kind)
		}
		add(c.ID+":current", c.Current, c.Kind)
	}
	for i, m := range temporalset.Distractors() {
		add(fmt.Sprintf("distractor:%d", i), m, "convention")
	}
	for i := 0; i < len(items); i += 16 { // as the docs index sends them
		if err := cl.RetainNow(ctx, bank, items[i:min(i+16, len(items))]); err != nil {
			t.Fatal(err)
		}
	}
	d, err := paths.Default()
	if err != nil {
		t.Fatal(err)
	}
	sec, err := config.LoadSecrets(d.SecretsFile())
	if err != nil {
		t.Fatal(err)
	}
	stable, err := hindsight.New(stableIDs(t, cfg.Server.URL), sec.APIKey, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return bank, stable, cfg
}

// temporalRankings runs each case's query through eng (the search every
// recall path runs, kinds asked as a search does; limit hits, 0 all) and
// checks that what a
// ranking on kinds and dates needs reaches the client.
func temporalRankings(t *testing.T, eng *recall.Engine, limit int) map[string][]recall.Hit {
	t.Helper()
	dates := map[string]time.Time{}
	for _, c := range temporalset.Cases() {
		for _, m := range append(c.Superseded, c.Current) {
			dates[m.Text] = m.At
		}
	}
	out := map[string][]recall.Hit{}
	for _, c := range temporalset.Cases() {
		res := eng.Search(context.Background(), recall.Query{Queries: []string{c.Query}, Current: temporalset.Project, Kinds: true, Limit: limit})
		for name, m := range res.Scopes {
			if !m.OK {
				t.Fatalf("%s: scope %s failed: %s", c.ID, name, m.Err)
			}
		}
		for _, h := range res.Hits {
			if len(h.Kinds) != 1 {
				t.Errorf("%s: hit %q has kinds %v, want its one kind", c.ID, h.Text, h.Kinds)
			}
			if at, ok := dates[h.Text]; ok && !h.Date.Equal(at) {
				t.Errorf("%s: hit %q dated %v, want its statement's %v", c.ID, h.Text, h.Date, at)
			}
		}
		if len(res.Hits) == 0 {
			t.Errorf("%s: no hit for %q", c.ID, c.Query)
		}
		out[c.ID] = res.Hits
	}
	return out
}

// asRanked is hits as the temporal set reads them.
func asRanked(hits []recall.Hit) []temporalset.Ranked {
	out := make([]temporalset.Ranked, len(hits))
	for i, h := range hits {
		out[i] = temporalset.Ranked{Text: h.Text, Score: h.Score, Reranker: h.Reranker, Group: h.Group}
	}
	return out
}

// The replay gate's temporal set (decision 0096 §2) on the pinned server:
// each case's query through the client's ranking as the defaults set it
// (recall.date_tiebreak), the shares checked against the recorded
// baseline. TEMPORAL_BASELINE_OUT=<file> writes this run's report as a
// baseline, to record a new floor once a ranking change ships.
func TestTemporalSet(t *testing.T) {
	bank, stable, cfg := temporalBank(t)
	margin := cfg.Recall.DateTiebreak
	eng := recall.Engine{Client: stable, Bank: bank, Timeout: 5 * time.Minute, DateTiebreak: margin}
	rankings := map[string][]temporalset.Ranked{}
	for id, hits := range temporalRankings(t, &eng, 10) {
		rankings[id] = asRanked(hits)
	}
	report := temporalset.EvaluateTiebreak(temporalset.Cases(), rankings, margin)
	t.Logf("temporal set, the default ranking (recall.date_tiebreak %v):\n%s", margin, report.Table())
	if out := os.Getenv("TEMPORAL_BASELINE_OUT"); out != "" {
		b := report.Baseline(fmt.Sprintf("client ranking (reranker score + current-project boost; within recall.date_tiebreak %v of a group's best, ordered newer date first, then own score, then id, taking the group's scores in that order; ids fixed by the gate) on the sandbox's pinned Hindsight", margin))
		b.Recorded = time.Now().UTC().Format("2006-01-02")
		data, _ := json.MarshalIndent(b, "", "  ")
		if err := os.WriteFile(out, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	base, err := temporalset.LoadBaseline()
	if err != nil {
		t.Fatal(err)
	}
	if fails := temporalset.Check(report, base); len(fails) > 0 {
		t.Errorf("the temporal set does worse than its baseline (internal/temporalset/baseline.json):\n%s", strings.Join(fails, "\n"))
	}
}
