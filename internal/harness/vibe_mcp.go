package harness

// Vibe's memory-call identity: block 5
// (https://github.com/Barben360/backsight/issues/507), 0104 D4 (ruled).
// The server's command line and env are vibe.go's contract (MCPArgs,
// MCPEnv).
//
// Vibe gives its memory server no session in _meta (stdio calls carry
// none, C15 §5) and none in the environment: the session arrives
// hook-injected into each call's arguments (_backsight_session, declared
// in the tools' schemas), written by the pre_tool hook on mcp_backsight.*
// (0104 D3's identity row). The server reads it from the arguments and
// fails closed when it is absent; the threat model is 0104 D4's ruled
// restatement (best-effort attribution, not a security boundary against
// a shell-equipped model).

// MCPCallSession is the session a memory call belongs to, read from the
// call's hook-injected _backsight_session argument (block 5's decoder);
// meta and getenv name none on Vibe. Block 5; "" until then, so every
// call fails closed where the session matters.
func (Vibe) MCPCallSession(meta map[string]any, getenv func(string) string) string { return "" }
