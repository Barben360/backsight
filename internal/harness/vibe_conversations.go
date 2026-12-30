package harness

import (
	"io"

	"github.com/Barben360/backsight/internal/transcript"
)

// Vibe's conversation store: block 6
// (https://github.com/Barben360/backsight/issues/508), 0104 D6 (the read
// path to settle with fixtures: the unified store under the recorded home
// vs the --output-dir export vs an app-server client) and D7 (ruled:
// record every session as interactive, #513 tracks a headless signal).
// Every method is a stub until then.

// Conversations are the session folders of <vibe home>/logs/session/
// (the unified store, C15 §8). Block 6; none until then.
func (Vibe) Conversations(env Env) []string { return nil }

// SessionOf is the session id of a conversation path (the unified
// store's unified/<session id>/ folder). Block 6; "" until then.
func (Vibe) SessionOf(path string) string { return "" }

// Size is the conversation's content-stream length. Block 6.
func (Vibe) Size(path string) (int64, error) { return 0, vibeNotYet("conversation size") }

// Open is the conversation's content stream from offset from. Block 6.
func (Vibe) Open(path string, from int64) (io.ReadCloser, error) {
	return nil, vibeNotYet("conversation reading")
}

// ReadConversation normalises the store's records (journal, chunks,
// projection states), unknown minors refused, never misread (0104 D6).
// Block 6.
func (Vibe) ReadConversation(r io.Reader, from int64) ([]transcript.Record, transcript.Stats, error) {
	return nil, transcript.Stats{}, vibeNotYet("conversation reading")
}
