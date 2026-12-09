package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/server/nativelock"
)

// pgMaintainedSince is the PostgreSQL whose release brought the last
// index fixes a database run on an older one needs (issue 412: the 18.2
// to 18.7 release notes). A database marked with an older one, or not
// marked (every instance an older backsight made ran 18.1), is due.
const pgMaintainedSince = "18.7.0"

// pgMaintainWait bounds the whole maintenance; each statement also has
// the server's statement_timeout, so none runs on after it.
var pgMaintainWait = 30 * time.Minute

// pgMaintainIndexes lists, as schema-qualified quoted names, the indexes
// the 18.2 to 18.7 release notes ask to rebuild: every GIN index (18.7:
// entries VACUUM left behind, posting tree pages lost; 18.2: parallel
// builds with the wrong ordering), GiST gist_trgm_ops (18.7), btree on
// bpchar (18.7), btree_gist's (18.6) and every index on ltree (18.2,
// 18.6). Plain indexes only (a partitioned one's partitions are listed
// themselves), the system's and TOAST's left out (18.7's TOAST fix is
// about REINDEX CONCURRENTLY, which backsight never runs).
const pgMaintainIndexes = `SELECT format('%I.%I', n.nspname, c.relname)
FROM pg_index i
JOIN pg_class c ON c.oid = i.indexrelid
JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_am am ON am.oid = c.relam
WHERE c.relkind = 'i' AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\_toast%'
AND (am.amname = 'gin'
  OR EXISTS (SELECT 1 FROM unnest(i.indclass) AS k(oc) JOIN pg_opclass o ON o.oid = k.oc
    WHERE o.opcname = 'gist_trgm_ops'
      OR (am.amname = 'btree' AND o.opcname IN ('bpchar_ops', 'bpchar_pattern_ops'))
      OR EXISTS (SELECT 1 FROM pg_depend d JOIN pg_extension x ON x.oid = d.refobjid
        WHERE d.classid = 'pg_opclass'::regclass AND d.objid = o.oid AND d.deptype = 'e' AND x.extname IN ('btree_gist', 'ltree')))
  OR EXISTS (SELECT 1 FROM pg_attribute a JOIN pg_type t ON t.oid = a.atttypid WHERE a.attrelid = i.indexrelid AND t.typname = 'ltree'))
ORDER BY 1`

// pgVectorVersions is pgvector's installed and default versions ("" when
// the database has no vector extension).
const pgVectorVersions = `SELECT e.extversion || ' ' || a.default_version FROM pg_extension e
JOIN pg_available_extensions a ON a.name = e.extname WHERE e.extname = 'vector'`

// PGMaintenance is what a start did to the database for the PostgreSQL
// it now runs on (issue 412): From is the PostgreSQL the database was
// last marked for ("" for none: an older backsight's), To this one's.
type PGMaintenance struct {
	From      string   `json:"from,omitempty"`
	To        string   `json:"to"`
	Reindexed []string `json:"reindexed,omitempty"`
	Analyzed  bool     `json:"analyzed,omitempty"`
	Vector    string   `json:"vector,omitempty"` // "0.8.5 → 0.8.7" when pgvector was updated
}

func (m PGMaintenance) String() string {
	from := m.From
	if from == "" {
		from = "an older PostgreSQL"
	}
	var parts []string
	if m.Analyzed {
		parts = append(parts, fmt.Sprintf("from %s: %d indexes rebuilt, statistics refreshed", from, len(m.Reindexed)))
	}
	if m.Vector != "" {
		parts = append(parts, "pgvector "+m.Vector)
	}
	return "PostgreSQL " + m.To + ": " + strings.Join(parts, "; ")
}

// pgMaintainedFile records the PostgreSQL the database was last brought
// up to, or created on.
func (n Native) pgMaintainedFile() string { return n.join(n.Root(), "postgres-maintained") }

// MarkMaintained records that the database runs on this binary's
// PostgreSQL with nothing left to bring up to it: written for a database
// backsight creates, and by server upgrade once it passed (never at the
// rebuild itself, which a rollback may follow).
func (n Native) MarkMaintained() error {
	if n.Err != nil {
		return n.Err
	}
	return fsutil.WriteAtomic(n.pgMaintainedFile(), []byte(nativelock.PGInstallation+"\n"), 0o644)
}

// ForgetMaintained removes the mark: a rollback's, since the previous
// backsight it leads back to may run an older PostgreSQL on the
// database, which the next upgrade must then bring up to its own again.
func (n Native) ForgetMaintained() error {
	if n.Err != nil {
		return n.Err
	}
	if err := os.Remove(n.pgMaintainedFile()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// pgMaintenanceDue: the database is not marked for pgMaintainedSince or
// later.
func (n Native) pgMaintenanceDue() bool {
	raw, err := os.ReadFile(n.pgMaintainedFile())
	if err != nil {
		return true
	}
	return pgVersionLess(strings.TrimSpace(string(raw)), pgMaintainedSince)
}

// pgVersionLess orders dotted versions numerically; one that does not
// parse is older than any.
func pgVersionLess(a, b string) bool {
	num := func(v string) ([]int, bool) {
		var out []int
		for _, p := range strings.Split(v, ".") {
			i, err := strconv.Atoi(p)
			if err != nil {
				return nil, false
			}
			out = append(out, i)
		}
		return out, len(out) > 0
	}
	x, okA := num(a)
	y, _ := num(b)
	if !okA {
		return true
	}
	return slices.Compare(x, y) < 0
}

// maintainPostgres brings the running database up to this binary's
// PostgreSQL, Maintain's step of Start: when it is due, a plain REINDEX of
// pgMaintainIndexes' indexes and an ANALYZE (18.6: a parallel GIN build
// could leave reltuples wrong; the caller marks it once the whole upgrade
// passed: MarkMaintained); and pgvector's extension
// updated to its library's version whenever it is behind. It runs in
// server upgrade's window, every client holding its sends, and on Linux
// before the API starts (on Windows the supervisor starts the API with
// the database: its queries wait on each rebuild's lock): plain REINDEX
// (each index rebuilt or not, never an invalid copy left, no TOAST index
// swapped as CONCURRENTLY does, 18.7's fix) rather than CONCURRENTLY.
// Each statement has a statement_timeout, the whole pgMaintainWait.
func (n Native) maintainPostgres(ctx context.Context) error {
	if n.Maintain == nil {
		return nil
	}
	m, did, err := n.pgMaintain(ctx)
	if err != nil {
		err = fmt.Errorf("bringing the database up to PostgreSQL %s: %w", nativelock.PGInstallation, err)
		n.Maintain(m, err)
		return err
	}
	if did {
		n.Maintain(m, nil)
	}
	return nil
}

func (n Native) pgMaintain(ctx context.Context) (PGMaintenance, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, pgMaintainWait)
	defer cancel()
	m := PGMaintenance{To: nativelock.PGInstallation}
	due := n.pgMaintenanceDue()
	if due {
		if raw, err := os.ReadFile(n.pgMaintainedFile()); err == nil {
			m.From = strings.TrimSpace(string(raw))
		}
	}
	db := NativeDB{n: n}
	if due {
		out, err := db.Query(ctx, pgMaintainIndexes)
		if err != nil {
			return m, false, fmt.Errorf("listing the indexes to rebuild: %w", err)
		}
		for _, l := range strings.Split(out, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				m.Reindexed = append(m.Reindexed, l)
			}
		}
	}
	vec, err := db.Query(ctx, pgVectorVersions)
	if err != nil {
		return m, false, fmt.Errorf("reading pgvector's version: %w", err)
	}
	var stmts []string
	for _, ix := range m.Reindexed {
		stmts = append(stmts, "REINDEX INDEX "+ix)
	}
	if due {
		stmts = append(stmts, "ANALYZE")
	}
	if have, want, ok := strings.Cut(vec, " "); ok && have != want {
		stmts = append(stmts, "ALTER EXTENSION vector UPDATE")
		m.Vector = have + " → " + want
	}
	if len(stmts) > 0 {
		args := []string{"-d", dbName, "-At", "-v", "ON_ERROR_STOP=1",
			"-c", "SET statement_timeout = '" + strconv.Itoa(int(pgMaintainWait/time.Second)) + "s'"}
		for _, s := range stmts {
			args = append(args, "-c", s)
		}
		if _, err := db.run(ctx, "psql", args...); err != nil {
			return m, false, err
		}
		m.Analyzed = due
	}
	return m, len(stmts) > 0, nil
}

// pgInstallationName is what an unpack names a directory of
// installations(): a PostgreSQL version, or a cut extraction of one.
var pgInstallationName = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(\.partial)?$`)

// PrunePostgres removes the PostgreSQL installations beside the one this
// binary runs, and cut extractions: once an upgrade passed nothing runs
// them (the database, a rollback's restore, every tool run this one).
// Only directories named as an unpack names them go; the current one is
// never touched. It returns what it removed.
func (n Native) PrunePostgres() ([]string, error) {
	if n.Err != nil {
		return nil, n.Err
	}
	dir := n.installations()
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var removed []string
	var errs []error
	for _, e := range ents {
		if !e.IsDir() || e.Name() == nativelock.PGInstallation || !pgInstallationName.MatchString(e.Name()) {
			continue
		}
		p := n.join(dir, e.Name())
		if err := os.RemoveAll(p); err != nil {
			errs = append(errs, err)
			continue
		}
		removed = append(removed, p)
	}
	return removed, errors.Join(errs...)
}
