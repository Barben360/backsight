package harness

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Barben360/backsight/internal/redact"
	"github.com/Barben360/backsight/internal/session"
	"github.com/Barben360/backsight/internal/transcript"
)

// Vibe's conversation store: block 6
// (https://github.com/Barben360/backsight/issues/508), 0104 D6 (the read
// path settled with the b6-* fixtures: the unified store read directly,
// not the --output-dir export — a copy written on exit behind a flag the
// user must pass — nor an app-server client) and D7 (ruled: record every
// session as interactive; no entrypoint signal is persisted, #513 tracks
// one).
//
// The store (C15 §8, verified against the b6-* runs): under <vibe home>/
// logs/session/unified/<session id>/ sit CURRENT (the pointer: generation,
// manifest sha, store_format, store_format_minor), meta.json (the session's
// identity, parent, children, working directory), listing-summary.json (the
// preview and the metadata — a subagent folder carries parent_session_id,
// root_session_id, subagent_spawn_key there, and has no meta.json of its
// own), journal/<seq>.jsonl (hash-chained recovery records), generations/
// <n>/{checkpoint,runtime-state,projection-state,manifest}.json and chunks/
// <sha256>.json (content-addressed).
//
// The content stream (the Conversations contract: every offset is an offset
// into the stream, never into a file) is the current generation's
// PROJECTION TIMELINE: CURRENT → generations/<n>/manifest.json →
// projection_state.chunks[], each chunk a JSON array of entries, and the
// stream is those entries in manifest order, one compacted JSON object per
// line. The projection is what the wheel itself reads for its previews
// (_projection.py's first_user_message_preview), and it carries what the
// attribution contract needs (issue #508 scope row 4): type "message" with
// role user — the user's own text only, the context hooks added lives in
// separate "notice" entries (verified on the b4-huge store: the user
// message holds one part, the hook context a hook_completed notice) —,
// role assistant — the reply, with createdAt ms timestamps on every entry,
// and type "effect" with detail.kind "tool" — one entry per tool call,
// its toolName and input; the answer (state.output) is not read. Tool
// outputs, reasoning and hook context never become turns.
//
// Store minors above vibeReadableMinor are refused, never misread (0104
// D6); gzip chunks (<digest>.json.gz, written from minor 11, named by the
// digest of their uncompressed bytes) are decompressed capped at
// vibeStreamMax, as Codex caps a rollout at rolloutMax.

const (
	// vibeStoreFormat is the unified store's format string (C15 §8).
	vibeStoreFormat = "mistral.vibe.unified-session-store/v1"

	// vibeOldestMinor is the oldest store minor this reader understands:
	// 10, what 3.2.9 writes. Older pointers exist in the wild — the wheel
	// restores pre-delta pointers whose store_format_minor is absent as
	// minor 1 (_storage.py's CurrentPointerV1, Field(default=1)) — but
	// their layout is not this reader's: D6 refuses unknown minors rather
	// than misreading, so they are refused too (an absent field decodes as
	// 0 and is refused with them). Reading them is the author's to rule
	// later.
	vibeOldestMinor = 10

	// vibeReadableMinor is the newest store minor this reader understands:
	// 10 (plain chunks, what 3.2.9 writes) and 11 (gzip chunks,
	// _storage.py's _GZIP_CHUNKS_MINOR). The minor-12 append-only log
	// layout (_LOG_LAYOUT_MINOR) is refused — flagged on #508 for the
	// author, who may rule reading it later.
	vibeReadableMinor = 11
)

// vibeStreamMax bounds a session's whole content stream: a store whose
// stream grows past it is refused (a decompression bomb never fills
// memory or blocks a flush). A variable so tests can shrink it. Codex's
// rolloutMax.
var vibeStreamMax int64 = 1 << 30

// vibeGenerationRE is what CURRENT's generation field may name: the
// zero-padded decimal the wheel writes (observed 0000000000000041) —
// digits only, so the name cannot leave the generations folder it is
// joined into.
var vibeGenerationRE = regexp.MustCompile(`^[0-9]+$`)

// vibeDigestRE is a chunk name the manifest may carry: the bare sha256
// digest the wheel names its chunk files with (_storage.py's
// _CHUNK_FILE_PATTERN ^([0-9a-f]{64})\.json(?:\.gz)?$) — hex only, so
// the name cannot leave the chunks folder it is joined into. A manifest
// is store data, not a trusted path source.
var vibeDigestRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// vibeLineMax bounds one stream line; a longer one is skipped (and
// counted) without being buffered. A variable so tests can shrink it.
var vibeLineMax = 16 << 20

// vibeCurrent is a store folder's CURRENT pointer.
type vibeCurrent struct {
	Generation       string `json:"generation"`
	ManifestSHA256   string `json:"manifest_sha256"`
	SessionID        string `json:"session_id"`
	SnapshotSequence int64  `json:"snapshot_sequence"`
	StoreFormat      string `json:"store_format"`
	StoreFormatMinor int    `json:"store_format_minor"`
}

// vibeStoreManifest is the parts of a generation's manifest.json the reader
// uses: the projection timeline's chunks, in order.
type vibeStoreManifest struct {
	ProjectionState struct {
		Chunks []string `json:"chunks"`
	} `json:"projection_state"`
	SessionID        string `json:"session_id"`
	Generation       string `json:"generation"`
	SnapshotSequence int64  `json:"snapshot_sequence"`
}

// vibeStoreDir splits a conversation path into its store folder and
// session id: <...>/logs/session/unified/<id>, or any file under it. ok
// is false when the path is not under a unified store or the id is not a
// valid session id.
func vibeStoreDir(path string) (dir, id string, ok bool) {
	dir = path
	for {
		parent := filepath.Dir(dir)
		if filepath.Base(parent) == "unified" {
			id = filepath.Base(dir)
			if !session.ValidID(id) {
				return "", "", false
			}
			return dir, id, true
		}
		if parent == dir {
			return "", "", false
		}
		dir = parent
	}
}

// vibeLoadManifest reads a store folder's CURRENT and current generation
// manifest, refusing a format or minor this reader does not understand
// (0104 D6: refuse unknown minors rather than misread).
func vibeLoadManifest(dir string) (*vibeStoreManifest, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "CURRENT"))
	if err != nil {
		return nil, err
	}
	var cur vibeCurrent
	if err := json.Unmarshal(raw, &cur); err != nil {
		return nil, fmt.Errorf("%s: CURRENT is not JSON: %w", dir, err)
	}
	if cur.StoreFormat != vibeStoreFormat {
		return nil, fmt.Errorf("%s: store format %q is not %q", dir, cur.StoreFormat, vibeStoreFormat)
	}
	if cur.StoreFormatMinor < vibeOldestMinor {
		return nil, fmt.Errorf("%s: store minor %d is before this reader's %d", dir, cur.StoreFormatMinor, vibeOldestMinor)
	}
	if cur.StoreFormatMinor > vibeReadableMinor {
		return nil, fmt.Errorf("%s: store minor %d is past this reader's %d", dir, cur.StoreFormatMinor, vibeReadableMinor)
	}
	if !vibeGenerationRE.MatchString(cur.Generation) {
		return nil, fmt.Errorf("%s: CURRENT names generation %q, not a decimal generation", dir, cur.Generation)
	}
	raw, err = os.ReadFile(filepath.Join(dir, "generations", cur.Generation, "manifest.json"))
	if err != nil {
		return nil, err
	}
	var m vibeStoreManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("%s: manifest is not JSON: %w", dir, err)
	}
	return &m, nil
}

// vibeChunkEntries reads one chunk — plain <digest>.json or gzip
// <digest>.json.gz (minor 11+; the manifest names the bare digest, the
// digest of the uncompressed bytes whatever the codec, _storage.py's
// _CHUNK_FILE_PATTERN) — and returns its entries raw. Decompression is
// capped at vibeStreamMax.
func vibeChunkEntries(dir, name string) ([]json.RawMessage, error) {
	if !vibeDigestRE.MatchString(name) {
		return nil, fmt.Errorf("%s: chunk name %q is not a sha256 digest", dir, name)
	}
	path := filepath.Join(dir, "chunks", name+".json")
	fh, err := os.Open(path)
	if err != nil {
		path += ".gz"
		fh, err = os.Open(path)
		if err != nil {
			return nil, err
		}
		gz, err := gzip.NewReader(fh)
		if err != nil {
			_ = fh.Close()
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		raw, err := io.ReadAll(io.LimitReader(gz, vibeStreamMax+1))
		_ = gz.Close()
		_ = fh.Close()
		if err != nil {
			return nil, err
		}
		if int64(len(raw)) > vibeStreamMax {
			return nil, fmt.Errorf("%s: decompresses past %d bytes", path, vibeStreamMax)
		}
		var entries []json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		return entries, nil
	}
	defer func() { _ = fh.Close() }()
	raw, err := io.ReadAll(io.LimitReader(fh, vibeStreamMax+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > vibeStreamMax {
		return nil, fmt.Errorf("%s: past %d bytes", path, vibeStreamMax)
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return entries, nil
}

// vibeStream assembles a store's content stream: the projection entries
// of the current generation, one compacted JSON object per line, in
// manifest order, bounded at vibeStreamMax.
func vibeStream(dir string) ([]byte, error) {
	m, err := vibeLoadManifest(dir)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	for _, name := range m.ProjectionState.Chunks {
		entries, err := vibeChunkEntries(dir, name)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			var line bytes.Buffer
			if err := json.Compact(&line, e); err != nil {
				return nil, fmt.Errorf("%s: chunk %s holds a bad entry: %w", dir, name, err)
			}
			line.WriteByte('\n')
			if int64(buf.Len()+line.Len()) > vibeStreamMax {
				return nil, fmt.Errorf("%s: content stream past %d bytes", dir, vibeStreamMax)
			}
			buf.Write(line.Bytes())
		}
	}
	return buf.Bytes(), nil
}

// vibeSizes caches a store's stream length by its CURRENT pointer: the
// pointer is rewritten on every generation bump, so its size and mtime
// validate the cache (Codex's contentSizes pattern, eviction included —
// one entry per store dir for the process's life). Open reads the stream
// fresh and never the cache, so only the Size hint can ever be stale, as
// Codex's.
var vibeSizes sync.Map // dir → vibeSizedStore

type vibeSizedStore struct {
	size    int64
	mtime   time.Time
	content int64
}

// Conversations are the session folders of env's Vibe, <vibe home>/logs/
// session/unified/<session id>/ (Locate's Conversations), sorted. A
// subagent's folder is not one: it is its parent's report (Subagents),
// as Codex's ruling reads a subagent thread — its listing-summary names a
// parent_session_id (verified on the b4-sub store: the root's meta.json
// child_sessions stays empty, so the child is found by its own marker,
// not by the parent's list). A folder without a CURRENT pointer (a
// partial write) or a symbolic link is not listed.
func (Vibe) Conversations(env Env) []string {
	dir := Vibe{}.Locate(env).Conversations
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(filepath.Join(dir, "unified"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() || !session.ValidID(e.Name()) {
			continue
		}
		path := filepath.Join(dir, "unified", e.Name())
		if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(path, "CURRENT")); err != nil {
			continue
		}
		if vibeParentID(path) != "" {
			continue // a subagent's folder: its parent's report
		}
		out = append(out, path)
	}
	sort.Strings(out)
	return out
}

// vibeParentID is the parent session id a store folder's listing-summary
// names ("" for a root session, and when the summary is absent or
// unreadable — a root's meta.json carries parent_session_id too, but the
// child folder has no meta.json, so the summary is the marker that works
// for both).
func vibeParentID(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, "listing-summary.json"))
	if err != nil {
		return ""
	}
	var ls struct {
		Entry struct {
			Metadata struct {
				ParentSessionID string `json:"parent_session_id"`
			} `json:"metadata"`
		} `json:"entry"`
	}
	if json.Unmarshal(raw, &ls) != nil {
		return ""
	}
	return ls.Entry.Metadata.ParentSessionID
}

// SessionOf is the session id of a conversation path (the unified
// store's unified/<session id> folder), "" when the path is not under
// one or the id is not valid.
func (Vibe) SessionOf(path string) string {
	_, id, ok := vibeStoreDir(path)
	if !ok {
		return ""
	}
	return id
}

// Size is the conversation's content-stream length in bytes (the
// projection timeline assembled per vibeStream), cached by the store's
// CURRENT pointer.
func (Vibe) Size(path string) (int64, error) {
	dir, _, ok := vibeStoreDir(path)
	if !ok {
		return 0, fmt.Errorf("%s: not a Vibe store folder", path)
	}
	pointer := filepath.Join(dir, "CURRENT")
	if fi, err := os.Stat(pointer); err == nil {
		if v, ok := vibeSizes.Load(dir); ok {
			c := v.(vibeSizedStore)
			if fi.Size() == c.size && fi.ModTime().Equal(c.mtime) {
				return c.content, nil
			}
			vibeSizes.Delete(dir)
		}
	}
	stream, err := vibeStream(dir)
	if err != nil {
		return 0, err
	}
	if fi, err := os.Stat(pointer); err == nil {
		vibeSizes.Store(dir, vibeSizedStore{size: fi.Size(), mtime: fi.ModTime(), content: int64(len(stream))})
	}
	return int64(len(stream)), nil
}

// vibeStreamReader is a store's content stream from offset from; the
// reader knows its store folder, so ReadConversation can read the cwd a
// read that starts mid-stream needs (Codex's rolloutStream pattern).
type vibeStreamReader struct {
	io.Reader
	closer io.Closer
	dir    string
	from   int64
}

func (s *vibeStreamReader) Close() error { return s.closer.Close() }

// Open is the conversation's content stream from offset from on. The
// stream is assembled per vibeStream (bounded at vibeStreamMax); what is
// skipped is assembled and discarded, as Codex skips decompressed bytes.
func (Vibe) Open(path string, from int64) (io.ReadCloser, error) {
	dir, _, ok := vibeStoreDir(path)
	if !ok {
		return nil, fmt.Errorf("%s: not a Vibe store folder", path)
	}
	if from < 0 {
		return nil, fmt.Errorf("%s: negative offset %d", path, from)
	}
	stream, err := vibeStream(dir)
	if err != nil {
		return nil, err
	}
	if from > int64(len(stream)) {
		from = int64(len(stream))
	}
	return &vibeStreamReader{
		Reader: bytes.NewReader(stream[from:]),
		closer: io.NopCloser(nil),
		dir:    dir,
		from:   from,
	}, nil
}

// vibeEntry is one projection timeline entry (the wire shape verified on
// the b3-*, b4-* and b6-* stores).
type vibeEntry struct {
	Type       string            `json:"type"`
	ID         string            `json:"id"`
	Role       string            `json:"role"`
	Content    []vibeContentPart `json:"content"`
	CreatedAt  int64             `json:"createdAt"`
	SessionID  string            `json:"sessionId"`
	TurnID     string            `json:"turnId"`
	ToolCallID string            `json:"toolCallId"`
	Outcome    *struct {
		Type string `json:"type"`
	} `json:"outcome"`
	Detail *struct {
		Kind     string                     `json:"kind"`
		ToolName string                     `json:"toolName"`
		Input    map[string]json.RawMessage `json:"input"`
	} `json:"detail"`
}

// vibeContentPart is one content part. The injected-context marks are read from
// both meta keys the store writes: "meta" with "vibe.injected" (the
// wheel's own INJECTED_META_KEY, _projection.py:143) and "_meta" with
// "vibe.hookContext" (the checkpoint history's mark, seen on b4-huge).
type vibeContentPart struct {
	Type  string         `json:"type"`
	Text  string         `json:"text"`
	Meta  map[string]any `json:"meta"`
	Meta_ map[string]any `json:"_meta"`
}

// vibeInjected says whether a content part is context a hook added, by
// either mark.
func vibeInjected(p vibeContentPart) bool {
	for _, m := range []map[string]any{p.Meta, p.Meta_} {
		if m == nil {
			continue
		}
		if v, ok := m["vibe.injected"].(bool); ok && v {
			return true
		}
		if v, ok := m["vibe.hookContext"].(bool); ok && v {
			return true
		}
	}
	return false
}

// vibeKnownTypes are the projection entry types the fixtures show; any
// other is counted as unknown (a rising count is a format change to look
// at, SPEC §14), never fatal.
var vibeKnownTypes = map[string]bool{"message": true, "notice": true, "effect": true}

// vibeTargetKeys: the input that names what a call acts on, first one
// that holds a string (Codex's list, plus "code" — a run_typescript
// call's program).
var vibeTargetKeys = []string{"cmd", "command", "file_path", "path", "query", "queries", "url", "input", "message", "name", "id", "code"}

// joinVibeText joins the text parts of content, skipping the parts a hook
// injected (either mark) — the attribution contract: what the user typed,
// not the context hooks added.
func joinVibeText(parts []vibeContentPart) string {
	var texts []string
	for _, p := range parts {
		if p.Type != "text" || vibeInjected(p) {
			continue
		}
		texts = append(texts, p.Text)
	}
	return strings.Join(texts, "\n")
}

// vibeAction is "<tool> <target>": its target the first string among
// vibeTargetKeys, first line only, redacted, cut at 100 runes (Codex's
// codexAction).
func vibeAction(tu transcript.ToolUse) string {
	keys := make([]string, 0, len(tu.Input))
	for k := range tu.Input {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, want := range vibeTargetKeys {
		for _, k := range keys {
			if k != want {
				continue
			}
			var v string
			if json.Unmarshal(tu.Input[k], &v) != nil {
				continue
			}
			v, _, _ = strings.Cut(strings.TrimSpace(v), "\n")
			if v == "" {
				continue
			}
			v, _ = redact.Text(v)
			if r := []rune(v); len(r) > 100 {
				v = string(r[:100])
			}
			return tu.Name + " " + v
		}
	}
	return tu.Name
}

// vibeLineID is a record's id: a UUID-shaped hash of its line, stable
// across reads and resumes (Codex's lineID; the projection entries carry
// ids of their own, but the hash is what a copy of the line keeps).
func vibeLineID(line []byte) string {
	s := sha256.Sum256(line)
	x := hex.EncodeToString(s[:16])
	return x[:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:]
}

// readVibeLine is the next complete line of br; a line longer than
// vibeLineMax comes back as tooLong with its length, its bytes discarded
// (Codex's readRolloutLine).
func readVibeLine(br *bufio.Reader) (line []byte, n int64, tooLong bool, err error) {
	for {
		chunk, err := br.ReadSlice('\n')
		n += int64(len(chunk))
		if !tooLong {
			if int64(len(line))+int64(len(chunk)) > int64(vibeLineMax) {
				tooLong, line = true, nil
			} else {
				line = append(line, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return line, n, tooLong, err
	}
}

// vibeCWD is the store's working directory (meta.json's
// environment.working_directory), "" when unreadable.
// vibeCWD is the store's working directory: meta.json's
// environment.working_directory, and when the folder has no meta.json —
// a subagent child's, observed on b4-sub — the listing-summary's
// entry.metadata.cwd, which every folder carries. "" when neither reads.
func vibeCWD(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err == nil {
		var m struct {
			Environment struct {
				WorkingDirectory string `json:"working_directory"`
			} `json:"environment"`
		}
		if json.Unmarshal(raw, &m) == nil && m.Environment.WorkingDirectory != "" {
			return m.Environment.WorkingDirectory
		}
	}
	raw, err = os.ReadFile(filepath.Join(dir, "listing-summary.json"))
	if err != nil {
		return ""
	}
	var ls struct {
		Entry struct {
			Metadata struct {
				CWD string `json:"cwd"`
			} `json:"metadata"`
		} `json:"entry"`
	}
	if json.Unmarshal(raw, &ls) != nil {
		return ""
	}
	return ls.Entry.Metadata.CWD
}

// ReadConversation normalises the complete lines of r, which starts at
// offset from of a store's content stream (Open's): the user's text, the
// assistant's replies, and one action per tool call with its input for
// attribution. Tool outputs (an effect's state.output), reasoning and
// the context hooks added (notice entries, injected parts) never become
// turns. An assistant message whose outcome is not "committed" (a
// rejected completion) is skipped, as Codex skips a compaction's summary;
// one whose outcome was left out reads as a reply — the wheel restores
// such an entry settled, "a published entry is never retracted"
// (_projection.py's rebase docstring), so the lenient reading is the
// wheel's own. Unknown entry types are counted, never fatal. A read that
// starts mid-stream takes the cwd from the store's meta.json, else its
// listing-summary, when r is Open's.
func (Vibe) ReadConversation(r io.Reader, from int64) ([]transcript.Record, transcript.Stats, error) {
	st := transcript.Stats{Consumed: from, Unknown: map[string]int{}}
	stream, _ := r.(*vibeStreamReader)
	cwd := ""
	if stream != nil && stream.from == from {
		cwd = vibeCWD(stream.dir)
	}
	br := bufio.NewReaderSize(r, 1<<16)
	var recs []transcript.Record
	off := from
	var prevTS time.Time
	for {
		raw, n, tooLong, err := readVibeLine(br)
		if errors.Is(err, io.EOF) {
			return recs, st, nil // partial or empty last line: not consumed
		}
		if err != nil {
			return recs, st, err
		}
		start := off
		off += n
		st.Consumed = off
		if tooLong {
			st.BadLines++
			continue
		}
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 {
			continue
		}
		var e vibeEntry
		if json.Unmarshal(raw, &e) != nil || e.Type == "" {
			st.BadLines++
			continue
		}
		if !vibeKnownTypes[e.Type] {
			st.Unknown[e.Type]++
			st.UnknownLines = append(st.UnknownLines, transcript.UnknownLine{Type: e.Type, End: off})
			continue
		}
		ts := time.UnixMilli(e.CreatedAt).UTC()
		if e.CreatedAt == 0 {
			ts = prevTS // missing: the previous record's time
		}
		prevTS = ts
		var turns []transcript.Turn
		var tools []transcript.ToolUse
		switch e.Type {
		case "message":
			var text string
			switch e.Role {
			case "user":
				text = joinVibeText(e.Content)
			case "assistant":
				// An outcome left out reads as a reply: the wheel restores
				// such an entry settled (_projection.py's rebase
				// docstring), so only a present, non-committed outcome
				// rejects it.
				if e.Outcome != nil && e.Outcome.Type != "" && e.Outcome.Type != "committed" {
					continue // a rejected completion: not a reply
				}
				text = joinVibeText(e.Content)
			default:
				continue // system, tool results and the like: no turn
			}
			if text = strings.TrimSpace(text); text == "" {
				continue
			}
			turns = []transcript.Turn{{Role: e.Role, Content: text, Timestamp: ts}}
		case "effect":
			if e.Detail == nil || e.Detail.Kind != "tool" {
				st.Unknown["effect"]++
				continue
			}
			tu := transcript.ToolUse{ID: e.ID, Name: e.Detail.ToolName, Input: e.Detail.Input}
			if e.ToolCallID != "" {
				// the call id the hook payloads carry (tool_call_id), so a
				// call's conversation record and its hook records correlate
				tu.ID = e.ToolCallID
			}
			if tu.Input == nil {
				tu.Input = map[string]json.RawMessage{}
			}
			turns = []transcript.Turn{{Role: "action", Content: vibeAction(tu), Timestamp: ts}}
			tools = []transcript.ToolUse{tu}
		case "notice":
			st.Unknown["notice"]++ // hook runs: known noise, the injected context's trace
			continue
		}
		if len(turns) == 0 {
			continue
		}
		sid := e.SessionID
		if sid == "" && stream != nil {
			_, sid, _ = vibeStoreDir(stream.dir)
		}
		recs = append(recs, transcript.Record{
			UUID: vibeLineID(raw), SessionID: sid, CWD: cwd,
			Timestamp: ts, Start: start, End: off, Turns: turns, Tools: tools,
		})
	}
}

// Subagents are the subagent folders of the session at path: the sibling
// folders under the same unified store whose listing-summary names
// path's session id as parent_session_id (verified on the b4-sub store:
// the root's meta.json child_sessions stays empty, so the children are
// found by their own marker). A subagent's folder is its report (0104
// D6), read like any conversation.
func (Vibe) Subagents(path string) []string {
	dir, id, ok := vibeStoreDir(path)
	if !ok {
		return nil
	}
	unified := filepath.Dir(dir)
	entries, err := os.ReadDir(unified)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() || e.Name() == id || !session.ValidID(e.Name()) {
			continue
		}
		p := filepath.Join(unified, e.Name())
		if vibeParentID(p) == id {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// AgentType is a subagent folder's agent type. "" for now: the store
// persists the subagent's template digest, not its type name (verified on
// the b4-sub store: the child's listing-summary agent_name is null); the
// type travels in the hook payloads (block 4's recordings). Known edge,
// flagged on #508.
func (Vibe) AgentType(path string) string { return "" }
