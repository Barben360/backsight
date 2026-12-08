package server

import (
	"maps"
	"slices"
	"testing"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/retain"
)

// The kinds recall.prompt_skip_kinds accepts (config.MemoryKinds) are the
// bank's kind label values and the kinds a note can have: a kind added to
// one is added to the three, or config validate refuses a real kind or
// accepts one the bank never tags.
func TestMemoryKindsAreTheBanks(t *testing.T) {
	var label []string
	for _, v := range kindValues {
		label = append(label, v[0])
	}
	want := slices.Sorted(slices.Values(config.MemoryKinds))
	if got := slices.Sorted(slices.Values(label)); !slices.Equal(got, want) {
		t.Errorf("bank kind label %v, config.MemoryKinds %v", got, want)
	}
	if got := slices.Sorted(maps.Keys(retain.Kinds)); !slices.Equal(got, want) {
		t.Errorf("retain.Kinds %v, config.MemoryKinds %v", got, want)
	}
}
