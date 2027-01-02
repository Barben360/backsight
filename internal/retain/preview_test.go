package retain

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/state"
)

func retainPreviewScope(model string, acknowledged bool) *consent.Record {
	return &consent.Record{HostID: "host", Provider: "openai", Model: model, EndpointHost: "api.mistral.ai",
		TermsVersion: consent.PreviewTermsVersion, Kind: consent.PreviewKind, NoticeURL: consent.PreviewNoticeURL,
		ConsentEpoch: "epoch", Acknowledged: acknowledged}
}

func TestReconcilePreviewDropLostRequiresManualScope(t *testing.T) {
	for _, tc := range []struct {
		name       string
		allow      bool
		scope      *consent.Record
		wantResend bool
	}{
		{name: "missing flag and scope"},
		{name: "flag without scope", allow: true},
		{name: "unacknowledged scope", allow: true, scope: retainPreviewScope("mistral-5-flash", false)},
		{name: "wrong model scope", allow: true, scope: retainPreviewScope("mistral-5-nano", true)},
		{name: "exact manual scope", allow: true, scope: retainPreviewScope("mistral-5-flash", true), wantResend: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := restoredEnv(t)
			e.f.PreviewModel = "mistral-5-flash"
			e.f.AllowPreview = tc.allow
			e.f.PreviewScope = tc.scope
			beforeS1, _, _ := LoadCursor(e.f.Dirs.CursorsDir(), "s1")
			beforeS2, _, _ := LoadCursor(e.f.Dirs.CursorsDir(), "s2")
			rec, err := e.f.Reconcile(context.Background())
			if !tc.wantResend {
				if err == nil || !strings.Contains(err.Error(), "--allow-preview") || !strings.Contains(e.f.Hold, "--allow-preview") || len(rec.Resend) != 0 {
					t.Fatalf("reconcile: %+v, %v; hold %q", rec, err, e.f.Hold)
				}
				for sid, before := range map[string]Cursor{"s1": beforeS1, "s2": beforeS2} {
					if cur, ok, _ := LoadCursor(e.f.Dirs.CursorsDir(), sid); !ok || !reflect.DeepEqual(cur, before) {
						t.Errorf("%s cursor changed: %+v, want %+v", sid, cur, before)
					}
				}
				if !e.f.Index.Has("u2") || !e.f.Index.Has(sessionKey("claude-memory", "s2", "w1")) {
					t.Error("sent-index entries dropped")
				}
				st, _ := state.Load(e.f.Dirs.StateFile())
				if st.RestoreEpoch != nil || st.Backfill != nil {
					t.Errorf("refusal recorded restore or queue state: %+v", st)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(rec.Resend, []string{"s1", "s2"}) {
				t.Fatalf("approved reconcile: %+v, %v", rec, err)
			}
			expect(t, e.flush("s1", Options{}), Sent, 1, 2)
			expect(t, e.flush("s2", Options{}), Sent, 1, 1)
		})
	}
}

func TestReconcilePreviewWithoutLossDoesNotNeedManualScope(t *testing.T) {
	e := twoDocEnv(t, false)
	e.f.PreviewModel = "mistral-5-flash"
	before, _, _ := LoadCursor(e.f.Dirs.CursorsDir(), "s1")
	rec, err := e.f.Reconcile(context.Background())
	if err != nil || len(rec.Resend) != 0 {
		t.Fatalf("no-loss reconcile: %+v, %v", rec, err)
	}
	if cur, ok, _ := LoadCursor(e.f.Dirs.CursorsDir(), "s1"); !ok || !reflect.DeepEqual(cur, before) {
		t.Errorf("cursor changed: %+v, want %+v", cur, before)
	}
}
