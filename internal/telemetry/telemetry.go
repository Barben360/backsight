// Package telemetry appends local JSONL events (SPEC §15, Appendix A.4).
// Nothing is ever sent anywhere.
package telemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/harnessid"
)

// Common fields carried by every event.
type Common struct {
	V             string // instruction-set version
	Session       string
	Project       string
	BinaryVersion string
	// Client is the coding tool the event comes from (harnessid ids), the
	// `client` field; empty is Claude Code.
	Client string
}

// Event is one telemetry record; its JSON fields are added to the common ones.
type Event interface{ EventName() string }

// Writer appends events to <state>/telemetry/events-YYYY-MM.jsonl (UTC month).
type Writer struct {
	dir      string
	common   Common
	now      func() time.Time
	failures atomic.Int64
	// discard: the writer of a command that writes nothing (Discard).
	discard bool
}

func New(stateDir string, c Common) *Writer {
	return &Writer{dir: filepath.Join(stateDir, "telemetry"), common: c, now: time.Now}
}

// Discard is a Writer that writes nothing: the read-only interfaces
// (`recall`, `mcp --read-only`, decision 0099) share code paths that log.
func Discard() *Writer { return &Writer{now: time.Now, discard: true} }

// Discards reports whether w is Discard's, or derived from it: its caller
// writes nothing.
func (w *Writer) Discards() bool { return w != nil && w.discard }

// For is a Writer whose events name project instead of w's (an import's
// events carry the import's project, not the command's). nil stays nil.
func (w *Writer) For(project string) *Writer {
	if w == nil {
		return nil
	}
	c := w.common
	c.Project = project
	return &Writer{dir: w.dir, common: c, now: w.now, discard: w.discard}
}

// ForSession is a Writer whose events name session instead of w's: an
// MCP server's writer is built once, each tool call names its own. An
// empty session keeps w's. nil stays nil.
func (w *Writer) ForSession(session string) *Writer {
	if w == nil || session == "" {
		return w
	}
	c := w.common
	c.Session = session
	return &Writer{dir: w.dir, common: c, now: w.now, discard: w.discard}
}

// ForClient is a Writer whose events name client (a harnessid id) instead
// of w's: the tick reports sessions of every coding tool. An empty client
// keeps w's. nil stays nil.
func (w *Writer) ForClient(client string) *Writer {
	if w == nil || client == "" {
		return w
	}
	c := w.common
	c.Client = client
	return &Writer{dir: w.dir, common: c, now: w.now}
}

// Failures counts events that could not be written by this Writer.
func (w *Writer) Failures() int64 { return w.failures.Load() }

// Dir is the directory of the month files.
func (w *Writer) Dir() string { return w.dir }

func (w *Writer) currentFile() string { return w.file(w.now()) }

func (w *Writer) file(t time.Time) string {
	return filepath.Join(w.dir, "events-"+t.UTC().Format("2006-01")+".jsonl")
}

// Emit appends e. It never fails the caller: errors and panics (a broken
// event type) are only counted. A write cut short by a full disk leaves a
// partial line; readers skip lines that do not parse.
func (w *Writer) Emit(e Event) {
	defer func() {
		if recover() != nil {
			w.failures.Add(1)
		}
	}()
	if err := w.emit(e); err != nil {
		w.failures.Add(1)
	}
}

func (w *Writer) emit(e Event) error {
	if w.discard {
		return nil
	}
	now := w.now()
	fields := map[string]any{}
	if r, ok := e.(Raw); ok {
		for k, v := range r.Fields {
			fields[k] = v
		}
	} else {
		raw, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &fields); err != nil {
			return err
		}
	}
	fields["ts"] = now.UTC().Format("2006-01-02T15:04:05.000Z")
	fields["v"] = w.common.V
	fields["event"] = e.EventName()
	fields["session"] = w.common.Session
	fields["project"] = w.common.Project
	fields["binary_version"] = w.common.BinaryVersion
	fields["client"] = harnessid.Or(w.common.Client)
	line, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	if err := fsutil.MkdirPrivate(w.dir); err != nil {
		return err
	}
	f, err := os.OpenFile(w.file(now), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	// One write of the whole line: O_APPEND keeps lines from several
	// processes whole on local filesystems.
	_, werr := f.Write(append(line, '\n'))
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

// WithClock is a Writer like w that reads time from now (the month file
// and ts of its events).
func (w *Writer) WithClock(now func() time.Time) *Writer {
	return &Writer{dir: w.dir, common: w.common, now: now, discard: w.discard}
}
