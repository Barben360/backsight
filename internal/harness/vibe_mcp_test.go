package harness

import "testing"

// vibe_mcp.go's ledger: block 5, https://github.com/Barben360/backsight/issues/507.
func init() {
	vibeOwns("vibe_mcp.go", vibePart{over: true, done: []string{"MCPCallSession"}})
}

// Block 5 is over: no stub of vibe_mcp.go is left.
func TestVibeMCPHasNoStubs(t *testing.T) {
	if p := vibeParts["vibe_mcp.go"]; !p.over || len(p.stubs) != 0 {
		t.Errorf("vibe_mcp.go: over %v, stubs %v", p.over, p.stubs)
	}
}

// The hook-injected argument names the call's session when it is a valid
// session id (0104 D4): the recorded fixture's id resolves.
func TestVibeCallSessionIsTheInjectedArgument(t *testing.T) {
	const sid = "8c5097e5-d04e-a10b-ca71-c9fd3c85db12" // mcp/tools-call.hook-injected-session.json
	if got := (Vibe{}).MCPCallSession(nil, map[string]any{VibeCallSessionArg: sid}, nil); got != sid {
		t.Errorf("injected argument: %q", got)
	}
}

// A call whose argument is absent, not a string, or not a session id has
// no session: the server fails closed where the session matters.
func TestVibeCallWithoutItsSessionHasNone(t *testing.T) {
	for name, args := range map[string]map[string]any{
		"no arguments":  nil,
		"absent":        {"queries": []string{"x"}},
		"empty":         {VibeCallSessionArg: ""},
		"not a string":  {VibeCallSessionArg: 42},
		"not an id":     {VibeCallSessionArg: "../../etc/passwd"},
		"too long":      {VibeCallSessionArg: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		"another field": {"session_id": "8c5097e5-d04e-a10b-ca71-c9fd3c85db12"},
		"null":          {VibeCallSessionArg: nil},
		"nested object": {VibeCallSessionArg: map[string]any{"id": "8c5097e5-d04e-a10b-ca71-c9fd3c85db12"}},
	} {
		if got := (Vibe{}).MCPCallSession(nil, args, nil); got != "" {
			t.Errorf("%s: session %q", name, got)
		}
	}
}

// meta and getenv name no session on Vibe (C15 §5) and are never read: no
// foreign or nested marker reaches a Vibe identity, even when it names a
// valid session id.
func TestVibeCallSessionIgnoresMetaAndEnvironment(t *testing.T) {
	const sid = "8c5097e5-d04e-a10b-ca71-c9fd3c85db12"
	foreign := func(k string) string {
		return map[string]string{
			"CODEX_SESSION_ID":       sid,
			"CODEX_THREAD_ID":        sid,
			"CLAUDE_CODE_SESSION_ID": sid,
			"VIBE_SESSION":           sid,
			"VIBE_SESSION_ID":        sid,
		}[k]
	}
	meta := map[string]any{"sessionId": sid, "session_id": sid}
	if got := (Vibe{}).MCPCallSession(meta, nil, foreign); got != "" {
		t.Errorf("meta and env alone: %q", got)
	}
	// The argument still wins when meta and env name another session.
	other := "01a1c72b-9533-7bb0-9002-52dca295a387"
	if got := (Vibe{}).MCPCallSession(
		map[string]any{"sessionId": other}, map[string]any{VibeCallSessionArg: sid}, foreign); got != sid {
		t.Errorf("argument with foreign meta and env: %q", got)
	}
}
