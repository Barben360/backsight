package harness

// Vibe's skills and user-facing strings: block 7
// (https://github.com/Barben360/backsight/issues/509), 0104 D9 (skills
// invoked /backsight:<name>, retro targets AGENTS.md, user-visible texts
// name Mistral Vibe, never "harness"). Stubs until then.

// Texts are the user-visible words about Mistral Vibe. Block 7; empty
// until then.
func (Vibe) Texts() Texts { return Texts{} }

// Skills are backsight's skill files for Mistral Vibe, by path relative
// to the plugin's root. Block 7; none until then.
func (Vibe) Skills(shim string) map[string][]byte { return nil }
