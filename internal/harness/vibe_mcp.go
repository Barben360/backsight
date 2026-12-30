package harness

import "github.com/Barben360/backsight/internal/session"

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

// VibeCallSessionArg is the argument the pre_tool hook injects into each
// memory call: the payload's own session id, overwriting any
// model-supplied value when hooks run (0104 D4). The tools' schemas
// declare it under this name (cli's args structs, whose json tags need
// the literal).
const VibeCallSessionArg = "_backsight_session"

// MCPCallSession is the session a memory call belongs to, read from the
// call's hook-injected _backsight_session argument when it is a valid
// session id; "" when the field is absent, not a string, or invalid, so
// every call fails closed where the session matters. meta and getenv
// name none on Vibe (C15 §5) and are never read: no foreign or nested
// marker (CODEX_SESSION_ID, CLAUDE_CODE_SESSION_ID, VIBE_SESSION) reaches
// a Vibe identity.
func (Vibe) MCPCallSession(_, args map[string]any, _ func(string) string) string {
	s, _ := args[VibeCallSessionArg].(string)
	if !session.ValidID(s) {
		return ""
	}
	return s
}
