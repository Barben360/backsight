package server

import (
	"maps"
	"slices"
	"testing"

	"github.com/Barben360/backsight/internal/config"
	"github.com/Barben360/backsight/internal/retain"
)

// The kinds recall.prompt_skip_kinds accepts (config.MemoryKinds) are the
// bank's kind label values, and the kinds a note can have are those but
// plan (decision 0096 §8: sessions hold plans, memory_store does not offer
// one): a kind added to one is added to the three, or config validate
// refuses a real kind or accepts one the bank never tags.
func TestMemoryKindsAreTheBanks(t *testing.T) {
	var label []string
	for _, v := range kindValues {
		label = append(label, v[0])
	}
	want := slices.Sorted(slices.Values(config.MemoryKinds))
	if got := slices.Sorted(slices.Values(label)); !slices.Equal(got, want) {
		t.Errorf("bank kind label %v, config.MemoryKinds %v", got, want)
	}
	notes := slices.DeleteFunc(slices.Clone(want), func(k string) bool { return k == "plan" })
	if got := slices.Sorted(maps.Keys(retain.Kinds)); !slices.Equal(got, notes) {
		t.Errorf("retain.Kinds %v, want config.MemoryKinds but plan %v", got, notes)
	}
}
