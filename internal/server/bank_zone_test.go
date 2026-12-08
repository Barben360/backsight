package server

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// server.timezone set: the template carries the bank's default_timezone,
// and its hash differs from the zone-less one, so a change of the key
// sends the template again. Unset: no zone in the template, the hash
// every install without the key already recorded (no resend at update).
func TestTheZoneIsPartOfTheTemplateOnlyWhenSet(t *testing.T) {
	if _, ok := Current("").Config["default_timezone"]; ok {
		t.Error("a zone-less template sets default_timezone")
	}
	if got := Current("Europe/Paris").Config["default_timezone"]; got != "Europe/Paris" {
		t.Errorf("default_timezone %v", got)
	}
	none, paris, ny := TemplateHash(""), TemplateHash("Europe/Paris"), TemplateHash("America/New_York")
	if none == paris || paris == ny {
		t.Errorf("hashes do not tell the zones apart: %s %s %s", none, paris, ny)
	}
	if Current("Europe/Paris").Zone() != "Europe/Paris" || Current("").Zone() != "" {
		t.Error("Zone does not read the template's zone back")
	}

	f := &fakeBank{banks: []string{"b"}, overrides: map[string]json.RawMessage{}}
	c := client(t, f)
	ctx := context.Background()
	res, err := ApplyBank(ctx, c, "b", none, false, Zone{Name: "Europe/Paris"})
	if err != nil || !res.Sent || res.Hash != paris {
		t.Fatalf("%+v %v", res, err)
	}
	if got := string(f.patches[0]["default_timezone"]); got != `"Europe/Paris"` {
		t.Errorf("zone sent: %s", got)
	}
	if res, _ := ApplyBank(ctx, c, "b", paris, false, Zone{Name: "Europe/Paris"}); res.Sent {
		t.Error("the same zone sent again")
	}
}

// The key removed: the zone backsight set is cleared (JSON null, the
// server's default again). A zone backsight never set, one set by hand on
// the server, is left as it is.
func TestAZoneBacksightSetIsClearedOnlyByIt(t *testing.T) {
	f := &fakeBank{banks: []string{"b"}, overrides: map[string]json.RawMessage{}}
	c := client(t, f)
	ctx := context.Background()
	if _, err := ApplyBank(ctx, c, "b", "", false, Zone{Name: "Europe/Paris"}); err != nil {
		t.Fatal(err)
	}
	res, err := ApplyBank(ctx, c, "b", TemplateHash("Europe/Paris"), false, Zone{Was: "Europe/Paris"})
	if err != nil || !res.Sent || res.Hash != TemplateHash("") {
		t.Fatalf("%+v %v", res, err)
	}
	if raw, ok := f.patches[1]["default_timezone"]; !ok || string(raw) != "null" {
		t.Errorf("not cleared: %s (sent %v)", raw, ok)
	}
	if _, ok := f.overrides["default_timezone"]; ok {
		t.Error("the bank still holds the zone")
	}

	f.overrides["default_timezone"] = json.RawMessage(`"Asia/Tokyo"`) // set by hand
	if _, err := ApplyBank(ctx, c, "b", "", true, Zone{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.patches[2]["default_timezone"]; ok || string(f.overrides["default_timezone"]) != `"Asia/Tokyo"` {
		t.Errorf("a zone set by hand was touched: %s", f.overrides["default_timezone"])
	}
	if drift, err := BankDrift(ctx, c, "b", ""); err != nil || len(drift) != 0 {
		t.Errorf("a zone set by hand is drift without the key: %v %v", drift, err)
	}
	if drift, _ := BankDrift(ctx, c, "b", "Europe/Paris"); strings.Join(drift, ",") != "default_timezone" {
		t.Errorf("another zone than the key's is no drift: %v", drift)
	}
}

// A recorded template keeps its zone: it hashes as the one sent.
func TestAnAppliedTemplateKeepsItsZone(t *testing.T) {
	p := filepath.Join(t.TempDir(), "bank-template.json")
	if err := SaveApplied(p, "America/New_York"); err != nil {
		t.Fatal(err)
	}
	got, err := LoadApplied(p)
	if err != nil || got.Hash() != TemplateHash("America/New_York") || got.Zone() != "America/New_York" {
		t.Errorf("%v: %s %q", err, got.Hash(), got.Zone())
	}
}
