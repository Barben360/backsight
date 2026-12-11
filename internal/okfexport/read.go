// Package okfexport writes the memory as a folder a person can read and
// compare: one Markdown file per observation with its source facts and
// their dates, and the pages, per project, in the Open Knowledge Format
// (decision 0101).
package okfexport

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/hindsight"
)

// Source is the memory as an export reads it: listings, one request per
// call (hindsight.ReadOnly, whose transport refuses anything but GET).
type Source interface {
	MemoriesPage(ctx context.Context, factType string, offset, limit int) ([]hindsight.Memory, int, error)
	PagesPage(ctx context.Context, offset, limit int) ([]hindsight.MentalModel, int, error)
}

// pageSize is the most the server answers at once; a variable so tests page.
var pageSize = 1000

// listAttempts: how often a listing is read when the memory changes under
// it, ListPause apart: a short burst of writes does not end the export.
const listAttempts = 3

var ListPause = 10 * time.Second

// ErrMoving: the memory kept changing while a listing was read.
var ErrMoving = errors.New("the memory kept changing while it was read")

// Bank is what an export reads of the server.
type Bank struct {
	Observations []hindsight.Memory
	Facts        map[string]hindsight.Memory
	Pages        []hindsight.MentalModel
}

// Read reads the whole memory, one request at a time. Observations come
// before facts, so that every fact one names was there when facts are read.
// progress, when not nil, is told what is read.
func Read(ctx context.Context, src Source, progress func(string)) (*Bank, error) {
	if progress == nil {
		progress = func(string) {}
	}
	b := &Bank{Facts: map[string]hindsight.Memory{}}
	memories := func(factType string) ([]hindsight.Memory, error) {
		return list(ctx, factType+" memories", func(m hindsight.Memory) string { return m.ID }, progress,
			func(ctx context.Context, offset int) ([]hindsight.Memory, int, error) {
				return src.MemoriesPage(ctx, factType, offset, pageSize)
			})
	}
	var err error
	if b.Observations, err = memories("observation"); err != nil {
		return nil, err
	}
	for _, ft := range []string{"world", "experience"} {
		facts, err := memories(ft)
		if err != nil {
			return nil, err
		}
		for _, f := range facts {
			b.Facts[f.ID] = f
		}
	}
	if b.Pages, err = list(ctx, "pages", func(m hindsight.MentalModel) string { return m.ID }, progress,
		func(ctx context.Context, offset int) ([]hindsight.MentalModel, int, error) {
			return src.PagesPage(ctx, offset, pageSize)
		}); err != nil {
		return nil, err
	}
	return b, nil
}

// list reads a whole listing, sorted by id. When the memory changes between
// two pages it starts again, then gives up.
func list[T any](ctx context.Context, what string, id func(T) string, progress func(string), read func(context.Context, int) ([]T, int, error)) ([]T, error) {
	for i := range listAttempts {
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(ListPause):
			}
		}
		all, whole, err := listOnce(ctx, what, id, progress, read)
		if err != nil {
			return nil, err
		}
		if whole {
			slices.SortFunc(all, func(a, b T) int { return strings.Compare(id(a), id(b)) })
			return all, nil
		}
	}
	return nil, fmt.Errorf("%w (%s)", ErrMoving, what)
}

// listOnce reads a listing page by page; whole is false when the memory
// changed under it, which by offset skips or repeats rows. Counting is not
// enough: a row deleted after it was read hides the one skipped. So the
// total must stay the same, and each page starts with the last row of the
// one before: rows do not change places (MemoriesPage), so what follows it
// is what was not read yet.
func listOnce[T any](ctx context.Context, what string, id func(T) string, progress func(string), read func(context.Context, int) ([]T, int, error)) (all []T, whole bool, err error) {
	total := 0
	for first := true; first || len(all) < total; first = false {
		items, n, err := read(ctx, max(0, len(all)-1))
		if err != nil {
			return nil, false, err
		}
		if first {
			total = n
			progress(fmt.Sprintf("reading %d %s", n, what))
		} else {
			if len(items) == 0 || id(items[0]) != id(all[len(all)-1]) {
				return nil, false, nil
			}
			items = items[1:]
		}
		if n != total || len(items) == 0 && len(all) < total {
			return nil, false, nil
		}
		all = append(all, items...)
	}
	return all, len(all) == total, nil
}
