package okfexport

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Barben360/backsight/internal/hindsight"
)

// fakeSource serves listings held in memory; before, when set, runs ahead
// of each page and may change them, or fail the read.
type fakeSource struct {
	memories map[string][]hindsight.Memory
	pages    []hindsight.MentalModel
	before   func(what string, offset int) error
	missing  int // rows the total counts and no page holds
	calls    int
}

func cut[T any](all []T, offset, limit int) []T {
	return slices.Clone(all[min(offset, len(all)):min(offset+limit, len(all))])
}

func (f *fakeSource) MemoriesPage(_ context.Context, factType string, offset, limit int) ([]hindsight.Memory, int, error) {
	f.calls++
	if f.before != nil {
		if err := f.before(factType, offset); err != nil {
			return nil, 0, err
		}
	}
	return cut(f.memories[factType], offset, limit), len(f.memories[factType]) + f.missing, nil
}

func (f *fakeSource) PagesPage(_ context.Context, offset, limit int) ([]hindsight.MentalModel, int, error) {
	f.calls++
	return cut(f.pages, offset, limit), len(f.pages), nil
}

func sourceOf(n int) *fakeSource {
	f := &fakeSource{memories: map[string][]hindsight.Memory{}}
	for _, ft := range []string{"observation", "world", "experience"} {
		for i := range n {
			f.memories[ft] = append(f.memories[ft], memory(fmt.Sprintf("%s-%d", ft, i), ft, "project:a"))
		}
	}
	for i := range n {
		f.pages = append(f.pages, hindsight.MentalModel{ID: fmt.Sprintf("page-%d", i), Content: "x"})
	}
	return f
}

func pageBy(t *testing.T, n int) {
	old := pageSize
	pageSize = n
	t.Cleanup(func() { pageSize = old })
}

func TestReadTakesEveryPageOfEveryListing(t *testing.T) {
	pageBy(t, 3)
	f := sourceOf(5)
	b, err := Read(context.Background(), f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Observations) != 5 || len(b.Facts) != 10 || len(b.Pages) != 5 || f.calls != 8 {
		t.Errorf("%d observations, %d facts, %d pages in %d calls", len(b.Observations), len(b.Facts), len(b.Pages), f.calls)
	}
}

// Each change, made between the first two pages, makes a listing by offset
// miss a memory that was there all along; the second leaves the count as it
// was. The listing is read again.
func TestAMemoryThatChangesWhileReadIsReadAgain(t *testing.T) {
	noPause(t)
	pageBy(t, 3)
	extra := memory("observation-9", "new", "project:a")
	for name, c := range map[string]struct {
		change func([]hindsight.Memory) []hindsight.Memory
		want   string
	}{
		"deleted":           {func(m []hindsight.Memory) []hindsight.Memory { return m[1:] }, "1 2 3 4 5 6 7 8"},
		"deleted and added": {func(m []hindsight.Memory) []hindsight.Memory { return append(slices.Clone(m[1:]), extra) }, "1 2 3 4 5 6 7 8 9"},
		"added on top":      {func(m []hindsight.Memory) []hindsight.Memory { return append([]hindsight.Memory{extra}, m...) }, "0 1 2 3 4 5 6 7 8 9"},
		"added further on":  {func(m []hindsight.Memory) []hindsight.Memory { return slices.Insert(slices.Clone(m), 5, extra) }, "0 1 2 3 4 5 6 7 8 9"},
		"moved to the top": {func(m []hindsight.Memory) []hindsight.Memory {
			return append([]hindsight.Memory{m[8]}, m[:8]...)
		}, "0 1 2 3 4 5 6 7 8"},
	} {
		f := sourceOf(9) // a whole number of pages
		changed := false
		f.before = func(what string, offset int) error {
			if what == "observation" && offset > 0 && !changed {
				changed = true
				f.memories[what] = c.change(f.memories[what])
			}
			return nil
		}
		b, err := Read(context.Background(), f, nil)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var ids []string
		for _, o := range b.Observations {
			ids = append(ids, strings.TrimPrefix(o.ID, "observation-"))
		}
		if got := strings.Join(ids, " "); got != c.want {
			t.Errorf("%s: read %s, want %s", name, got, c.want)
		}
	}
}

// A server whose total and pages disagree is never taken for complete, nor
// asked for ever.
func TestAListingShorterThanItsTotalIsAnError(t *testing.T) {
	pageBy(t, 3)
	noPause(t)
	f := sourceOf(5)
	f.missing = 1
	if _, err := Read(context.Background(), f, nil); !errors.Is(err, ErrMoving) || f.calls > 10 {
		t.Errorf("%v after %d calls", err, f.calls)
	}
}

// noPause makes the tries of a changing listing follow each other.
func noPause(t *testing.T) {
	old := ListPause
	ListPause = 0
	t.Cleanup(func() { ListPause = old })
}

// A listing that changed is read again only after a pause (a burst of
// writes passes meanwhile), which a cancelled export does not wait out.
func TestAChangingListingWaitsBeforeItsNextTry(t *testing.T) {
	pageBy(t, 2)
	old := ListPause
	ListPause = time.Hour
	t.Cleanup(func() { ListPause = old })
	ctx, cancel := context.WithCancel(context.Background())
	f := sourceOf(50)
	f.before = func(what string, offset int) error {
		if what == "observation" && offset > 0 {
			f.memories[what] = f.memories[what][1:]
			cancel() // the first try failed: the pause must not run to its end
		}
		return nil
	}
	// Without the pause it would try again at once and give up (ErrMoving);
	// a pause blind to the context would hang until the test's deadline.
	if _, err := Read(ctx, f, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("%v after %d calls", err, f.calls)
	}
}

func TestAMemoryThatNeverSettlesIsAnError(t *testing.T) {
	pageBy(t, 2)
	noPause(t)
	f := sourceOf(50)
	f.before = func(what string, offset int) error {
		if what == "world" && offset > 0 {
			f.memories[what] = f.memories[what][1:]
		}
		return nil
	}
	if b, err := Read(context.Background(), f, nil); !errors.Is(err, ErrMoving) || b != nil {
		t.Errorf("a bank: %t, %v", b != nil, err)
	}
}

func TestAFailedPageIsAnError(t *testing.T) {
	pageBy(t, 2)
	f := sourceOf(5)
	down := errors.New("down")
	f.before = func(what string, offset int) error {
		if what == "experience" && offset > 0 {
			return down
		}
		return nil
	}
	if b, err := Read(context.Background(), f, nil); !errors.Is(err, down) || b != nil {
		t.Errorf("a bank: %t, %v", b != nil, err)
	}
}

// A secret still in the memory is masked in the files and counted, among
// the exported memories only.
func TestSecretsAreMasked(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a1B2c3D4e5F6", 3)
	f := sourceOf(1)
	f.memories["observation"][0].Text = "the token is " + secret
	f.memories["observation"][0].SourceMemoryIDs = []string{"world-0"}
	f.memories["world"][0].Text = "use " + secret
	f.pages[0].Content, f.pages[0].Tags = "page "+secret, []string{"project:b"}
	b, err := Read(context.Background(), f, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range readTree(t, export(t, b, Options{})) {
		if strings.Contains(text, secret) {
			t.Errorf("%s holds the secret:\n%s", name, text)
		}
	}
	for projects, want := range map[string]int{"": 3, "a": 2, "b": 1} {
		opt := Options{}
		if projects != "" {
			opt.Projects = []string{projects}
		}
		if x, err := New(context.Background(), b, opt, nil); err != nil || x.Masked != want {
			t.Errorf("projects %q: %d masked, want %d (%v)", projects, x.Masked, want, err)
		}
	}
}

// Ctrl-C while the texts are searched for secrets, the longest part on a
// large memory, stops the command.
func TestAnInterruptStopsTheSearchForSecrets(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	x, err := New(ctx, testBank(), Options{}, func(s string) {
		if strings.Contains(s, "secrets") {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) || x != nil {
		t.Errorf("an export: %t, %v", x != nil, err)
	}
}
