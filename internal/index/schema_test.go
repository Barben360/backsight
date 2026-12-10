package index

import (
	"bytes"
	"database/sql"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

var updateFixture = flag.Bool("update-fixture", false, "write testdata/schema-NNNN.db of the registry's head")

// fixturePath is the committed index file of schema head (one row in
// each table of that schema), from the release that shipped it.
func fixturePath(head int) string {
	return filepath.Join("testdata", fmt.Sprintf("schema-%04d.db", head))
}

// embeddedHead is the head of this binary's registry.
func embeddedHead(t *testing.T) int {
	t.Helper()
	reg, err := LoadRegistry(Embedded)
	if err != nil {
		t.Fatal(err)
	}
	return Head(reg)
}

// released pins every shipped migration (each release adds its own).
var released = map[string]string{
	"0001-initial":      "37f78317d2a3e98e9bf642e31337171222f525d2ecb7c6bf1b1d115097a9d331",
	"0002-collection":   "71de9e2b47e97357ff58bd793ef4214e6a5b2aff71999383539b5b74278c9500",
	"0003-machines":     "56ecc20ae3dc7e45e6d287313addffac6f277b8fe741019da27a000167f766ef",
	"0004-telemetry":    "aaf75e2f8a157bcb6bbd81f2ffad7baa37049dba73b543277596a87b347f98c1",
	"0005-waiting":      "a36ea344d07e8cc422223b4e6bb06664e4b0c43cfdc5ba22c4ad0aed987c8f7e",
	"0006-client":       "228345391978a865f9dc58a143b7a9c8731c142f0bc4bacd6fd45bab7052981a",
	"0007-indexes":      "dfe70a2dbc885213383ccc4170de8fab0bb957a93c9548252e39dc6e9865b1e0",
	"0008-source":       "bb3aead1103761f80caed4968cf8b573cd694eca308e7d2c184fca26ee64679a",
	"0009-kinds":        "51a7ef457941b870834f8e26652b83a3858ba93cc17b3497d2c91d5c82f779ac",
	"0010-store-reason": "25fd68befa9b32cf3bac3f301eda3784988d7b23e09f195a06ec35ecae7ef368",
}

// rowKey starts every row table: the line it came from.
const rowKey = "source_file offset "

var schemaTables = []struct{ name, cols string }{
	{"tel_prompt", rowKey + "ts session project binary_version v n decision reason plen lang above injected ids_n top ms nudged hinted detector chars empty client"},
	{"tel_outcome", rowKey + "ts session project binary_version v n ids_n searched credited credit_source contradicted client"},
	{"tel_reply", rowKey + "ts session project binary_version v n credit searched client"},
	{"tel_briefing", rowKey + "ts session project binary_version v ids_n chars source client"},
	{"tel_briefing_outcome", rowKey + "ts session project binary_version v used_n client"},
	{"tel_tool", rowKey + "ts session project binary_version v name ms hits ok live queries_n queries_none_returned result_chars client"},
	{"tel_tool_use", rowKey + "ts session project binary_version v n name ids_n subagent client"},
	{"tel_credit", rowKey + "ts session project binary_version v verdict ids_n ok client"},
	{"tel_credit_check", rowKey + "ts session project binary_version v outcome shown flags after_block client"},
	{"tel_stop_block", rowKey + "ts session project binary_version v outcome paths shown subagent client"},
	{"tel_retire", rowKey + "ts session project binary_version v action ids_n client"},
	{"tel_feedback_settle", rowKey + "ts session project binary_version v shows credits misses unknown late client"},
	{"tel_feedback_error", rowKey + "ts session project binary_version v reason client"},
	{"tel_gate", rowKey + "ts session project binary_version v n decision reason client"},
	{"tel_retain", rowKey + "ts session project binary_version v document items status ms client"},
	{"tel_hook_failure", rowKey + "ts session project binary_version v hook kind ms client"},
	{"tel_job", rowKey + "ts session project binary_version v name status ms client"},
	{"tel_attribution", rowKey + "ts session project binary_version v turn subagent base applied path_rule source client"},
	{"tel_store", rowKey + "ts session project binary_version v result kind client reason"},
	{"tel_dashboard", rowKey + "ts session project binary_version v action ms pages client"},
	{"tel_config", rowKey + "ts session project binary_version v sha256 client"},
	{"tel_ids", rowKey + "ts kind pos memory_id"},
	{"tel_prompt_scopes", rowKey + "ts scope ok ms raw"},
	{"tel_config_values", rowKey + "ts key value"},
	{"events", rowKey + "ts kind session project binary_version fields client"},
	{"turns", rowKey + "ts session turn agent project n machine binary_version client"},
	{"shows", rowKey + "pos ts session key turn agent path memory_id rank reranker boost rank_without_boost score_without_boost project client source kinds"},
	{"settles", rowKey + "pos key memory_id show_at outcome settle_ts client"},
	{"credits", rowKey + "pos ts session turn agent project memory_id verdict client"},
	{"stops", rowKey + "ts session turn agent outcome stop_check flags client"},
	{"retirements", rowKey + "pos ts session kind memory_id verdict outcome note_id client kinds"},
	{"recalls", rowKey + "pos ts session turn agent path memory_id rank rank_without_boost reranker boost score_without_boost flags client source kinds"},
	{"imports", rowKey + "pos ts source key memory_id at outcome rank client"},
	{"journal_other", rowKey + "ts session kind client"},
	{"ledger", "memory_id shown credits credits_at misses misses_at last_shown last_credited wrong hidden_since unhidden_at imported_shown imported_credits"},
	{"local_status", "id ingested_at notes_queued notes_oldest_at quarantined quarantine_oldest_at sessions_waiting reach_last_ok reach_failing_since breaker_failures breaker_open_until backup_created_at backup_verified_at backup_ok update_checked_at update_newer update_check_failed backfill_sessions backfill_paused waiting_sessions"},
	{"cursors", "source_file kind size offset head_len head_sha256 ingested_at last_ts missing"},
	{"ingest_errors", "source_file offset reason at"},
	{"meta", "key value"},
	{"show_sets", rowKey + "ts session turn agent path flags client"},
	{"server_snapshots", rowKey + "ts day ok error world experience observation documents links observations ops_pending ops_processing ops_completed ops_failed ops_other consolidation_pending consolidation_failed last_consolidated_at"},
	{"server_snapshot_projects", rowKey + "ts day project memories"},
	{"server_days", rowKey + "ts bucket world experience observation"},
	{"server_day_llm", rowKey + "ts bucket operation input output cached thoughts requests"},
	{"server_day_llm_status", rowKey + "ts bucket operation status n"},
	{"doctor_runs", rowKey + "ts check_id status"},
	{"memory_docs", rowKey + "ts memory_id outcome doc_kind document session created_day fact_type"},
	{"memory_days", rowKey + "ts day n complete"},
	{"doc_ops", rowKey + "ts operation_id document session status created_at updated_at retries units no_units"},
	{"scans", rowKey + "ts count live forgotten pages ms"},
	{"metrics_other", rowKey + "ts family kind"},
	{"pc_fetch", "id fetched_at size mtime sha256 ingested_at"},
	{"pc_docs", "machine os first_seen at binary_version until_day"},
	{"pc_days", "machine day version noon prompts hit_n hit_d used_n used_d cov_n cov_d wrong_n wrong_d ctx_chars ctx_sessions flow_n flow_d lat0 lat1 lat2 lat3 lat4 lat5 lat6 lat7 lat8"},
	{"pc_ignored", "pos machine reason"},
}

var schemaViews = []string{"turn_final_stop", "document_status", "memory_doc", "memory_day", "memory_coverage", "doc_op", "server_day"}

func TestReleasedMigrationsArePinned(t *testing.T) {
	reg, err := LoadRegistry(Embedded)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkPins(reg, released); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaColumns(t *testing.T) {
	ix := mustOpen(t, opts(t, tempDirs(t), nil))
	defer mustClose(t, ix)
	if ix.Schema() != 10 {
		t.Fatalf("schema %d, want 10", ix.Schema())
	}
	for _, tc := range schemaTables {
		got := columnsOf(t, ix.sh.w, tc.name)
		if want := strings.Fields(tc.cols); !slices.Equal(got, want) {
			t.Errorf("%s columns\n got %v\nwant %v", tc.name, got, want)
		}
	}
	for _, v := range schemaViews {
		var n int
		if err := ix.sh.w.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type='view' AND name=?`, v).Scan(&n); err != nil || n != 1 {
			t.Errorf("view %s: n=%d err=%v", v, n, err)
		}
	}
	var tables int
	if err := ix.sh.w.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%' AND name <> 'schema_migrations'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != len(schemaTables) {
		t.Errorf("%d tables, the test lists %d: a table is missing from schemaTables", tables, len(schemaTables))
	}
}

// columnTypes is every column's declared type, by name; typeOf names the
// columns whose type differs by table. A name or an enum is TEXT (an
// INTEGER affinity would turn the project "007" into 7), a time, count or
// flag INTEGER, a score REAL.
var (
	columnTypes = map[string]string{
		"source_file": "TEXT", "session": "TEXT", "project": "TEXT", "binary_version": "TEXT", "v": "TEXT", "client": "TEXT",
		"decision": "TEXT", "reason": "TEXT", "lang": "TEXT", "detector": "TEXT", "empty": "TEXT",
		"credited": "TEXT", "credit_source": "TEXT", "credit": "TEXT", "source": "TEXT", "name": "TEXT",
		"live": "TEXT", "verdict": "TEXT", "outcome": "TEXT", "flags": "TEXT", "action": "TEXT",
		"document": "TEXT", "status": "TEXT", "hook": "TEXT", "kind": "TEXT", "turn": "TEXT", "base": "TEXT",
		"applied": "TEXT", "path_rule": "TEXT", "result": "TEXT", "sha256": "TEXT", "memory_id": "TEXT",
		"scope": "TEXT", "key": "TEXT", "fields": "TEXT", "agent": "TEXT", "path": "TEXT", "stop_check": "TEXT",
		"note_id": "TEXT", "head_sha256": "TEXT", "day": "TEXT", "error": "TEXT", "check_id": "TEXT",
		"operation": "TEXT", "operation_id": "TEXT", "doc_kind": "TEXT", "created_day": "TEXT", "fact_type": "TEXT",
		"family": "TEXT", "paths": "TEXT", "kinds": "TEXT",

		"offset": "INTEGER", "ts": "INTEGER", "n": "INTEGER", "plen": "INTEGER", "above": "INTEGER",
		"injected": "INTEGER", "ids_n": "INTEGER", "ms": "INTEGER", "nudged": "INTEGER", "hinted": "INTEGER",
		"chars": "INTEGER", "searched": "INTEGER", "contradicted": "INTEGER", "used_n": "INTEGER",
		"hits": "INTEGER", "ok": "INTEGER", "subagent": "INTEGER", "shown": "INTEGER", "after_block": "INTEGER",
		"shows": "INTEGER", "credits": "INTEGER", "misses": "INTEGER", "unknown": "INTEGER", "late": "INTEGER",
		"items": "INTEGER", "pages": "INTEGER", "pos": "INTEGER", "raw": "INTEGER", "machine": "INTEGER",
		"rank": "INTEGER", "rank_without_boost": "INTEGER", "show_at": "INTEGER", "settle_ts": "INTEGER",
		"at": "INTEGER", "credits_at": "INTEGER", "misses_at": "INTEGER", "last_shown": "INTEGER",
		"last_credited": "INTEGER", "wrong": "INTEGER", "hidden_since": "INTEGER", "unhidden_at": "INTEGER",
		"imported_shown": "INTEGER", "id": "INTEGER", "ingested_at": "INTEGER", "notes_queued": "INTEGER",
		"notes_oldest_at": "INTEGER", "quarantined": "INTEGER", "quarantine_oldest_at": "INTEGER",
		"sessions_waiting": "INTEGER", "reach_last_ok": "INTEGER", "reach_failing_since": "INTEGER",
		"breaker_failures": "INTEGER", "breaker_open_until": "INTEGER", "backup_created_at": "INTEGER",
		"backup_verified_at": "INTEGER", "backup_ok": "INTEGER", "update_checked_at": "INTEGER",
		"update_newer": "INTEGER", "update_check_failed": "INTEGER", "backfill_sessions": "INTEGER",
		"backfill_paused": "INTEGER", "waiting_sessions": "TEXT", "size": "INTEGER", "head_len": "INTEGER", "last_ts": "INTEGER",
		"missing": "INTEGER", "world": "INTEGER", "experience": "INTEGER", "observation": "INTEGER",
		"documents": "INTEGER", "links": "INTEGER", "observations": "INTEGER", "ops_pending": "INTEGER",
		"ops_processing": "INTEGER", "ops_completed": "INTEGER", "ops_failed": "INTEGER", "ops_other": "INTEGER",
		"consolidation_pending": "INTEGER", "consolidation_failed": "INTEGER", "last_consolidated_at": "INTEGER",
		"memories": "INTEGER", "bucket": "INTEGER", "input": "INTEGER", "output": "INTEGER", "cached": "INTEGER",
		"thoughts": "INTEGER", "requests": "INTEGER", "complete": "INTEGER", "created_at": "INTEGER",
		"updated_at": "INTEGER", "retries": "INTEGER", "units": "INTEGER", "no_units": "INTEGER", "count": "INTEGER",
		"forgotten": "INTEGER", "queries_n": "INTEGER", "queries_none_returned": "INTEGER", "result_chars": "INTEGER",

		"os": "TEXT", "first_seen": "TEXT", "until_day": "TEXT", "version": "TEXT", "mtime": "INTEGER",
		"fetched_at": "INTEGER", "noon": "INTEGER", "prompts": "INTEGER",
		"hit_n": "INTEGER", "hit_d": "INTEGER", "used_d": "INTEGER", "cov_n": "INTEGER",
		"cov_d": "INTEGER", "wrong_n": "INTEGER", "wrong_d": "INTEGER", "ctx_chars": "INTEGER",
		"ctx_sessions": "INTEGER", "flow_n": "INTEGER", "flow_d": "INTEGER",
		"lat0": "INTEGER", "lat1": "INTEGER", "lat2": "INTEGER", "lat3": "INTEGER", "lat4": "INTEGER",
		"lat5": "INTEGER", "lat6": "INTEGER", "lat7": "INTEGER", "lat8": "INTEGER",

		"top": "REAL", "reranker": "REAL", "boost": "REAL", "score_without_boost": "REAL",
		"imported_credits": "REAL",
	}
	typeOf = map[string]string{
		"ledger.credits": "REAL", "ledger.misses": "REAL", // decayed weights
		"tel_config_values.value": "REAL", "meta.value": "TEXT",
		"scans.live":      "INTEGER",                                                       // a count there, an enum in tel_tool
		"pc_docs.machine": "TEXT", "pc_days.machine": "TEXT", "pc_ignored.machine": "TEXT", // an id, not turns' flag
	}
)

// TestSchemaColumnTypes: every column has the declared type its contract
// says (columnTypes); a new column must be added there.
func TestSchemaColumnTypes(t *testing.T) {
	ix := mustOpen(t, opts(t, tempDirs(t), nil))
	defer mustClose(t, ix)
	for _, tc := range schemaTables {
		rows, err := ix.sh.w.Query(`SELECT name, type FROM pragma_table_info(?) ORDER BY cid`, tc.name)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var name, typ string
			if err := rows.Scan(&name, &typ); err != nil {
				t.Fatal(err)
			}
			want, ok := typeOf[tc.name+"."+name]
			if !ok {
				want, ok = columnTypes[name]
			}
			if !ok {
				t.Errorf("%s.%s (%s): not in columnTypes", tc.name, name, typ)
				continue
			}
			if typ != want {
				t.Errorf("%s.%s is %s, want %s", tc.name, name, typ, want)
			}
		}
		_ = rows.Close()
	}
}

func columnsOf(t *testing.T, q interface {
	Query(string, ...any) (*sql.Rows, error)
}, table string) []string {
	t.Helper()
	rows, err := q.Query(fmt.Sprintf(`SELECT name FROM pragma_table_info('%s') ORDER BY cid`, table))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, c)
	}
	return cols
}

func TestSchemaConstraints(t *testing.T) {
	ix := mustOpen(t, opts(t, tempDirs(t), nil))
	defer mustClose(t, ix)
	w := ix.sh.w
	ins := `INSERT INTO shows(source_file, "offset", pos, ts) VALUES ('f', 0, 0, 1)`
	if _, err := w.Exec(ins); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Exec(ins); err == nil {
		t.Error("a duplicate (source_file, offset, pos) was accepted")
	}
	if _, err := w.Exec(`INSERT INTO shows(source_file, "offset", pos, ts) VALUES ('f', 0, 1, 1)`); err != nil {
		t.Errorf("another pos of the same line refused: %v", err)
	}
	// pos defaults to 0, so a line's single row and its pos 0 collide.
	if _, err := w.Exec(`INSERT INTO credits(source_file, "offset", ts) VALUES ('f', 0, 1)`); err != nil {
		t.Fatal(err)
	}
	var pos int
	if err := w.QueryRow(`SELECT pos FROM credits`).Scan(&pos); err != nil || pos != 0 {
		t.Errorf("pos default %d, err %v", pos, err)
	}
	bad := []string{
		`INSERT INTO credits(source_file, "offset", ts) VALUES ('f', 0, 2)`,
		`INSERT INTO tel_prompt_scopes(source_file, "offset", ts, scope) VALUES ('f', 0, 1, 'a')`,
		`INSERT INTO tel_prompt_scopes(source_file, "offset", ts, scope) VALUES ('f', 0, 1, 'a')`,
		`INSERT INTO tel_config_values(source_file, "offset", ts, key) VALUES ('f', 0, 1, 'a')`,
		`INSERT INTO tel_config_values(source_file, "offset", ts, key) VALUES ('f', 0, 1, 'a')`,
		`INSERT INTO tel_ids(source_file, "offset", ts, pos, memory_id) VALUES ('f', 0, 1, 0, 'm')`,
		`INSERT INTO tel_ids(source_file, "offset", ts, pos, memory_id) VALUES ('f', 0, 1, 0, 'm')`,
		`INSERT INTO stops(source_file, "offset") VALUES (NULL, 0)`,
		`INSERT INTO cursors(source_file, kind) VALUES ('f', 'other')`,
		`INSERT INTO local_status(id) VALUES (2)`,
		`INSERT INTO pc_fetch(id) VALUES (2)`,
		`INSERT INTO pc_docs(machine) VALUES ('m')`,
		`INSERT INTO pc_days(machine, day, version) VALUES ('m', 'd', '')`,
		`INSERT INTO ingest_errors(source_file, "offset", reason) VALUES ('f', 0, NULL)`,
		`INSERT INTO tel_ids(source_file, "offset", ts, kind, pos, memory_id) VALUES ('f', 0, 1, 'prompt', 0, NULL)`,
	}
	for i, q := range bad {
		_, err := w.Exec(q)
		first := i == 1 || i == 3 || i == 5 // the first of each duplicate pair is valid
		if first {
			if err != nil {
				t.Errorf("refused: %s: %v", q, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("accepted: %s", q)
		}
	}
}

// TestNullTimeRefused: a row without its time never enters the index (the
// line goes to ingest_errors instead).
func TestNullTimeRefused(t *testing.T) {
	ix := mustOpen(t, opts(t, tempDirs(t), nil))
	defer mustClose(t, ix)
	for _, tc := range schemaTables {
		col := "ts"
		switch tc.name {
		case "settles":
			col = "settle_ts"
		case "ledger", "local_status", "cursors", "ingest_errors", "meta", "pc_fetch", "pc_docs", "pc_days", "pc_ignored":
			continue
		}
		cols, vals := `source_file, "offset", `+col, `'f', 0, NULL`
		if tc.name == "tel_ids" { // memory_id is NOT NULL too: supply it so only the time can fail
			cols, vals = cols+", memory_id", vals+", 'm'"
		}
		q := fmt.Sprintf(`INSERT INTO %s(%s) VALUES (%s)`, tc.name, cols, vals)
		_, err := ix.sh.w.Exec(q)
		if want := "NOT NULL constraint failed: " + tc.name + "." + col; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", q, err, want)
		}
	}
}

// collectionIndexes are the indexes of the tables of 0002 (X), in place of
// the time and memory_id ones of 0001's row tables.
var collectionIndexes = map[string][]string{
	"show_sets":                {"ts"},
	"server_snapshots":         {"day"},
	"server_snapshot_projects": {"day"},
	"server_days":              {"bucket"},
	"server_day_llm":           {"bucket"},
	"server_day_llm_status":    {"bucket"},
	"doctor_runs":              {"ts"},
	"memory_docs":              {"memory_id", "document", "session", "created_day"},
	"memory_days":              {"day"},
	"doc_ops":                  {"operation_id", "document"},
	"scans":                    {"ts"},
	"metrics_other":            {"ts"},
}

// TestSchemaIndexes: the indexes the dashboard queries rely on.
func TestSchemaIndexes(t *testing.T) {
	ix := mustOpen(t, opts(t, tempDirs(t), nil))
	defer mustClose(t, ix)
	want := map[string][]string{}
	for _, tc := range schemaTables {
		f := strings.Fields(tc.cols)
		if !strings.HasPrefix(tc.cols, rowKey) || tc.name == "ingest_errors" {
			continue
		}
		if cols, ok := collectionIndexes[tc.name]; ok {
			for _, c := range cols {
				want[tc.name] = append(want[tc.name], tc.name+"_"+c+":"+c)
			}
			continue
		}
		tcol := "ts"
		if tc.name == "settles" {
			tcol = "settle_ts"
		}
		want[tc.name] = append(want[tc.name], tc.name+"_"+tcol+":"+tcol)
		if slices.Contains(f, "memory_id") {
			want[tc.name] = append(want[tc.name], tc.name+"_memory_id:memory_id")
		}
	}
	for _, n := range []string{"shows", "stops", "credits", "turns"} {
		want[n] = append(want[n], n+"_session_turn:session,turn")
	}
	// 0007: the days calendar's covering index, and tel_retain by document
	want["tel_prompt"] = append(want["tel_prompt"], "tel_prompt_calendar:ts,project,reason,decision,injected,session")
	want["tel_retain"] = append(want["tel_retain"], "tel_retain_document:document,ts,source_file,offset,status,ms")
	for tbl, idx := range want {
		var got []string
		rows, err := ix.sh.w.Query(`SELECT il.name, group_concat(ii.name) FROM pragma_index_list(?) il
			JOIN pragma_index_info(il.name) ii WHERE il.origin = 'c' GROUP BY il.name`, tbl)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var n, c string
			if err := rows.Scan(&n, &c); err != nil {
				t.Fatal(err)
			}
			got = append(got, n+":"+c)
		}
		_ = rows.Close()
		slices.Sort(got)
		slices.Sort(idx)
		if !slices.Equal(got, idx) {
			t.Errorf("%s indexes\n got %v\nwant %v", tbl, got, idx)
		}
	}
}

func TestViews(t *testing.T) {
	ix := mustOpen(t, opts(t, tempDirs(t), nil))
	defer mustClose(t, ix)
	w := ix.sh.w
	for _, q := range []string{
		`INSERT INTO stops(source_file, "offset", ts, session, turn, agent, outcome) VALUES
		 ('a', 0, 1, 's', 1, 'main', 'blocked'), ('a', 10, 2, 's', 1, 'main', 'blocked'),
		 ('b', 0, 3, 's', 1, 'main', 'done'), ('a', 5, 4, 's', 2, 'main', 'blocked'), ('a', 7, 5, 's', 1, 'sub', 'ok')`,
		`INSERT INTO tel_retain(source_file, "offset", ts, document, status, ms) VALUES
		 ('a', 0, 5, 'd', 'queued', 1), ('a', 9, 5, 'd', 'done', 2), ('a', 3, 1, 'e', 'failed', 3)`,
	} {
		if _, err := w.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	got := queryStrings(t, w, `SELECT session||'/'||turn||'/'||agent||'/'||outcome||'/'||ts FROM turn_final_stop ORDER BY turn, agent`)
	want := []string{"s/1/main/done/3", "s/1/sub/ok/5", "s/2/main/undeclared/4"}
	if !slices.Equal(got, want) {
		t.Errorf("turn_final_stop %v, want %v", got, want)
	}
	got = queryStrings(t, w, `SELECT document||'/'||status||'/'||ms FROM document_status ORDER BY document`)
	want = []string{"d/done/2", "e/failed/3"}
	if !slices.Equal(got, want) {
		t.Errorf("document_status %v, want %v", got, want)
	}
}

func queryStrings(t *testing.T, w *sql.DB, q string) []string {
	t.Helper()
	rows, err := w.Query(q)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// onePerTable inserts one row into every table, each column valued by its
// declared type; cursors and local_status carry their constrained values.
func onePerTable(t *testing.T, w *sql.DB) {
	t.Helper()
	for _, tc := range schemaTables {
		rows, err := w.Query(fmt.Sprintf(`SELECT name, type FROM pragma_table_info('%s') ORDER BY cid`, tc.name))
		if err != nil {
			t.Fatal(err)
		}
		var names, vals []string
		for rows.Next() {
			var n, ty string
			if err := rows.Scan(&n, &ty); err != nil {
				t.Fatal(err)
			}
			names = append(names, `"`+n+`"`)
			switch {
			case n == "kind" && tc.name == "cursors":
				vals = append(vals, `'journal'`)
			case n == "id" && (tc.name == "local_status" || tc.name == "pc_fetch"):
				vals = append(vals, "1")
			case ty == "INTEGER":
				vals = append(vals, "1")
			case ty == "REAL":
				vals = append(vals, "0.5")
			default:
				vals = append(vals, `'x'`)
			}
		}
		_ = rows.Close()
		q := fmt.Sprintf(`INSERT INTO %s(%s) VALUES (%s)`, tc.name, strings.Join(names, ","), strings.Join(vals, ","))
		if _, err := w.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func schemaOf(t *testing.T, w *sql.DB) []string {
	t.Helper()
	return queryStrings(t, w, `SELECT type||'|'||name||'|'||tbl_name||'|'||coalesce(sql,'') FROM sqlite_schema ORDER BY type, name`)
}

func counts(t *testing.T, w *sql.DB) map[string]int {
	t.Helper()
	out := map[string]int{}
	names := append([]string{"schema_migrations"}, func() []string {
		var n []string
		for _, tc := range schemaTables {
			n = append(n, tc.name)
		}
		return n
	}()...)
	for _, n := range names {
		var c int
		if err := w.QueryRow("SELECT count(*) FROM " + n).Scan(&c); err != nil {
			t.Fatal(err)
		}
		out[n] = c
	}
	return out
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	src, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		t.Fatal(err)
	}
	dst, err := os.Create(to)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
}

// withTest is the embedded registry plus a test-only migration, numbered
// head+1.
func withTest(t *testing.T) fs.FS {
	t.Helper()
	m := fstest.MapFS{}
	ents, err := fs.ReadDir(Embedded, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		b, err := fs.ReadFile(Embedded, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		m[e.Name()] = &fstest.MapFile{Data: b}
	}
	m[fmt.Sprintf("%04d-test.sql", embeddedHead(t)+1)] = &fstest.MapFile{Data: []byte("ALTER TABLE shows ADD COLUMN extra INTEGER; CREATE INDEX shows_extra ON shows(extra);")}
	return m
}

// fixtureCounts is the row count of each table of a fixture file, read
// from a copy (the fixture itself is never opened).
func fixtureCounts(t *testing.T, fixture string) map[string]int {
	t.Helper()
	cp := filepath.Join(t.TempDir(), "fixture.db")
	copyFile(t, fixture, cp)
	db, err := sql.Open(driverName, "file:"+cp)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	out := map[string]int{}
	for _, n := range queryStrings(t, db, `SELECT name FROM sqlite_schema WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`) {
		var c int
		if err := db.QueryRow("SELECT count(*) FROM " + n).Scan(&c); err != nil {
			t.Fatal(err)
		}
		out[n] = c
	}
	return out
}

// TestSchemaFixture: each committed testdata/schema-NNNN.db, from the
// release that shipped schema NNNN, keeps its rows and equals a fresh
// build when opened with the registry, and with a later migration on top;
// the tables a later migration added are empty.
func TestSchemaFixture(t *testing.T) {
	head := embeddedHead(t)
	if *updateFixture {
		d := tempDirs(t)
		ix := mustOpen(t, opts(t, d, nil))
		onePerTable(t, ix.sh.w)
		mustClose(t, ix)
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		copyFile(t, mainFile(d), fixturePath(head))
		t.Logf("wrote %s", fixturePath(head))
	}
	fixtures, err := filepath.Glob("testdata/schema-[0-9][0-9][0-9][0-9].db")
	if err != nil {
		t.Fatal(err)
	}
	for v := 1; v <= head; v++ {
		if !slices.Contains(fixtures, fixturePath(v)) {
			t.Fatalf("%s is missing: run with -update-fixture at that release and commit it", fixturePath(v))
		}
	}
	fresh := func(reg fs.FS) []string {
		ix := mustOpen(t, opts(t, tempDirs(t), reg))
		defer mustClose(t, ix)
		return schemaOf(t, ix.sh.w)
	}
	for _, fixture := range fixtures {
		before := fixtureCounts(t, fixture)
		for _, tc := range []struct {
			name string
			reg  fs.FS
			head int
		}{{"released", nil, head}, {"with a later migration", withTest(t), head + 1}} {
			t.Run(filepath.Base(fixture)+"/"+tc.name, func(t *testing.T) {
				d := tempDirs(t)
				copyFile(t, fixture, mainFile(d))
				ix := mustOpen(t, opts(t, d, tc.reg))
				defer mustClose(t, ix)
				if ix.Schema() != tc.head {
					t.Fatalf("schema %d, want %d", ix.Schema(), tc.head)
				}
				if got, want := schemaOf(t, ix.sh.w), fresh(tc.reg); !slices.Equal(got, want) {
					t.Errorf("schema differs from a fresh build\n got %s\nwant %s", strings.Join(got, "\n"), strings.Join(want, "\n"))
				}
				got := counts(t, ix.sh.w)
				for _, tbl := range schemaTables {
					n, had := before[tbl.name]
					switch {
					case had && n != 1:
						t.Errorf("%s: the fixture holds %d rows, want 1", tbl.name, n)
					case had && got[tbl.name] != 1:
						t.Errorf("%s: %d rows kept, want 1", tbl.name, got[tbl.name])
					case !had && got[tbl.name] != 0:
						t.Errorf("%s, added after the fixture: %d rows, want 0", tbl.name, got[tbl.name])
					}
				}
				if want := tc.head; got["schema_migrations"] != want {
					t.Errorf("schema_migrations %d rows, want %d", got["schema_migrations"], want)
				}
			})
		}
	}
}

// TestClientMigrationKeepsRowsAsClaudeCode: an index built before the
// client column (the schema-0005 fixture, a row in each table) keeps its
// rows through migration 0006, each reading claude-code, and a second open
// changes nothing.
func TestClientMigrationKeepsRowsAsClaudeCode(t *testing.T) {
	counts := fixtureCounts(t, fixturePath(5))
	for _, tbl := range clientTables {
		if counts[tbl] == 0 {
			t.Fatalf("the 0005 fixture has no row in %s: the test would be vacuous", tbl)
		}
	}
	d := tempDirs(t)
	copyFile(t, fixturePath(5), mainFile(d))
	for pass := 1; pass <= 2; pass++ {
		ix := mustOpen(t, opts(t, d, nil))
		if ix.Schema() < 6 {
			t.Fatalf("pass %d: schema %d", pass, ix.Schema())
		}
		for _, tbl := range clientTables {
			var n, cc int
			if err := ix.sh.w.QueryRow(`SELECT count(*), count(CASE WHEN client = 'claude-code' THEN 1 END) FROM `+tbl).Scan(&n, &cc); err != nil {
				t.Fatalf("%s: %v", tbl, err)
			}
			if n != counts[tbl] || cc != n {
				t.Errorf("pass %d: %s has %d rows (was %d), %d claude-code", pass, tbl, n, counts[tbl], cc)
			}
		}
		mustClose(t, ix)
	}
}

// TestClientMigrationRewritesNoRow: migration 0006 only changes the schema
// text, so its cost on a user's index does not grow with the rows (about
// 20 ms on an empty index and on one of 160 MB alike): every client table's
// root page, which holds the schema-0005 fixture's row, is byte for byte
// the same after the migration. A backfill (UPDATE … SET client) or a
// table rebuild would rewrite it.
func TestClientMigrationRewritesNoRow(t *testing.T) {
	counts := fixtureCounts(t, fixturePath(5))
	for _, tbl := range clientTables {
		if counts[tbl] == 0 {
			t.Fatalf("the 0005 fixture has no row in %s: the test would be vacuous", tbl)
		}
	}
	before, err := os.ReadFile(fixturePath(5))
	if err != nil {
		t.Fatal(err)
	}
	pageSize := int(before[16])<<8 | int(before[17])
	if pageSize == 1 {
		pageSize = 65536 // the header's encoding of 64 KiB
	}
	d := tempDirs(t)
	copyFile(t, fixturePath(5), mainFile(d))
	ix := mustOpen(t, opts(t, d, nil))
	if ix.Schema() < 6 {
		t.Fatalf("schema %d", ix.Schema())
	}
	roots := map[string]int{}
	for _, tbl := range clientTables {
		var root int
		if err := ix.sh.w.QueryRow(`SELECT rootpage FROM sqlite_schema WHERE type = 'table' AND name = ?`, tbl).Scan(&root); err != nil {
			t.Fatalf("%s: %v", tbl, err)
		}
		roots[tbl] = root
	}
	mustClose(t, ix) // checkpointed: the pages are in the main file
	after, err := os.ReadFile(mainFile(d))
	if err != nil {
		t.Fatal(err)
	}
	for _, tbl := range clientTables {
		lo, hi := (roots[tbl]-1)*pageSize, roots[tbl]*pageSize
		if roots[tbl] < 2 || hi > len(before) || hi > len(after) {
			t.Errorf("%s: root page %d outside the files (%d and %d bytes)", tbl, roots[tbl], len(before), len(after))
			continue
		}
		if !bytes.Equal(before[lo:hi], after[lo:hi]) {
			t.Errorf("%s: migration 0006 rewrote its root page %d", tbl, roots[tbl])
		}
	}
}

// clientTables are the tables migration 0006 gave the client column.
var clientTables = []string{
	"tel_prompt", "tel_outcome", "tel_reply", "tel_briefing", "tel_briefing_outcome", "tel_tool", "tel_tool_use",
	"tel_credit", "tel_credit_check", "tel_stop_block", "tel_retire", "tel_feedback_settle", "tel_feedback_error",
	"tel_gate", "tel_retain", "tel_hook_failure", "tel_job", "tel_attribution", "tel_store", "tel_dashboard",
	"tel_config", "events", "turns", "show_sets", "shows", "settles", "credits", "stops", "retirements",
	"recalls", "imports", "journal_other",
}
