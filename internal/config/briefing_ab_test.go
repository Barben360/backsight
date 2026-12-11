package config

import (
	"fmt"
	"testing"
)

// Decision 0100 §4: with recall.briefing_ab on, the draw is about even
// over many sessions and the same for one session every time.
func TestBriefingABDrawIsEvenAndStable(t *testing.T) {
	r := Recall{Briefing: "recent", BriefingAB: true}
	const n = 20000
	model := 0
	for i := range n {
		id := fmt.Sprintf("%08x-%04x-4%03x-a%03x-%012x", i*2654435761, i%65536, i%4096, (i*7)%4096, i*40503)
		b, arm := r.BriefingFor(id)
		if b != arm || (arm != "model" && arm != "recent") {
			t.Fatalf("%s drew briefing %q arm %q", id, b, arm)
		}
		for range 3 {
			if b2, arm2 := r.BriefingFor(id); b2 != b || arm2 != arm {
				t.Fatalf("%s drew %q then %q", id, arm, arm2)
			}
		}
		if arm == "model" {
			model++
		}
	}
	// 20,000 fair draws fall within 48.5-51.5 % but about once in 10^4.
	if share := float64(model) / n; share < 0.485 || share > 0.515 {
		t.Errorf("model drawn %d of %d (%.3f), want about half", model, n, share)
	}
	// Sequential ids too: the draw does not follow the id's last digit.
	model = 0
	for i := range 1000 {
		if _, arm := r.BriefingFor(fmt.Sprintf("session-%d", i)); arm == "model" {
			model++
		}
	}
	if model < 440 || model > 560 {
		t.Errorf("model drawn %d of 1000 sequential ids", model)
	}
}

// Off, the setting is the briefing and nothing is drawn; pages are kept
// while any session may be served one.
func TestBriefingABOffKeepsTheSetting(t *testing.T) {
	for _, b := range []string{"model", "recent"} {
		r := Recall{Briefing: b}
		if got, arm := r.BriefingFor("s1"); got != b || arm != "" {
			t.Errorf("off, briefing %q: got %q arm %q", b, got, arm)
		}
	}
	for _, c := range []struct {
		r    Recall
		want bool
	}{{Recall{Briefing: "model"}, true}, {Recall{Briefing: "recent"}, false}, {Recall{Briefing: "recent", BriefingAB: true}, true}} {
		if got := c.r.BriefingPages(); got != c.want {
			t.Errorf("%+v: pages %v, want %v", c.r, got, c.want)
		}
	}
}
