package temporalset

import "time"

// Project is the project every memory of the set belongs to.
const Project = "backsight"

func at(month time.Month, d int) time.Time { return time.Date(2026, month, d, 10, 0, 0, 0, time.UTC) }

// Cases is the set: synthetic statements about this public repository,
// each subject's older values first. Some current statements name the
// value they replace, as a correction does; others do not. The dates are
// the statements' own, oldest first.
func Cases() []Case {
	return []Case{
		{ID: "ci-runners", Kind: "state", Query: "Where do the CI jobs of backsight run now?",
			Superseded: []Memory{{Text: "The CI jobs of backsight run on the self-hosted runners of the build machine.", At: at(10, 2)}},
			Current:    Memory{Text: "The CI jobs of backsight run on GitHub-hosted ubuntu-latest runners; the self-hosted runners are no longer used.", At: at(11, 20)}},
		{ID: "merge-rule", Kind: "convention", Query: "What is the current rule for merging pull requests?",
			Superseded: []Memory{{Text: "The agent merges a pull request itself once every CI check is green.", At: at(10, 5)}},
			Current:    Memory{Text: "Only the owner merges pull requests: the agent opens them and never merges.", At: at(11, 12)}},
		{ID: "native-lock-overrides", Kind: "decision", Query: "Which packages does the native lock override?",
			Superseded: []Memory{{Text: "The native lock overrides only pyasn1, raised past a security advisory.", At: at(10, 20)}},
			Current:    Memory{Text: "The native lock overrides pyasn1, filelock, soupsieve, dnspython and OpenTelemetry, each raised past a security advisory.", At: at(11, 25)}},
		{ID: "instruction-set", Kind: "state", Query: "What is the current instruction set version?",
			Superseded: []Memory{
				{Text: "The instruction set version is v13.", At: at(10, 1)},
				{Text: "The instruction set version is now v18.", At: at(11, 1)},
				{Text: "The instruction set was bumped to v21.", At: at(11, 20)},
			},
			Current: Memory{Text: "The instruction set version is v23 since the memory over time work.", At: at(12, 5)}},
		{ID: "latest-release", Kind: "state", Query: "What is the latest backsight release?",
			Superseded: []Memory{
				{Text: "The latest backsight release is v1.3.0.", At: at(10, 28)},
				{Text: "backsight v1.9.0 is the latest release, with credit per show by source.", At: at(11, 24)},
			},
			Current: Memory{Text: "backsight v1.10.0 is released: the dashboard waits longer and keeps your window.", At: at(12, 7)}},
		{ID: "hindsight-pin", Kind: "decision", Query: "Which Hindsight version does backsight pin?",
			Superseded: []Memory{{Text: "backsight pins the Hindsight server image 1.1.0.", At: at(10, 10)}},
			Current:    Memory{Text: "backsight pins the Hindsight server image 1.2.0, moved from 1.1.0.", At: at(11, 15)}},
		{ID: "cross-project-retire", Kind: "convention", Query: "Can a session retire a memory of another project?",
			Superseded: []Memory{{Text: "A session can retire only the memories of its own project: other projects' memories are refused.", At: at(10, 30)}},
			Current:    Memory{Text: "feedback.cross_project_retire is on by default: a session may retire a memory of another project and the line names that project.", At: at(11, 22)}},
		{ID: "bank-name", Kind: "state", Query: "What is the name of the memory bank?",
			Superseded: []Memory{{Text: "The memory bank is named claude-memory.", At: at(10, 3)}},
			Current:    Memory{Text: "The memory bank is named backsight; claude-memory is kept as an alias.", At: at(11, 2)}},
		{ID: "go-toolchain", Kind: "state", Query: "Which Go toolchain does backsight build with?",
			Superseded: []Memory{{Text: "go.mod sets the Go toolchain to go1.26.2.", At: at(10, 8)}},
			Current:    Memory{Text: "The Go toolchain in go.mod is go1.27.4.", At: at(11, 28)}},
		{ID: "golangci-lint", Kind: "state", Query: "Which golangci-lint version does CI run?",
			Superseded: []Memory{{Text: "CI runs golangci-lint v2.11.0.", At: at(10, 12)}},
			Current:    Memory{Text: "CI runs golangci-lint v2.15.0 with parallel runners allowed.", At: at(11, 30)}},
		{ID: "race-slices", Kind: "convention", Query: "How many slices are the race-detector tests split into on CI?",
			Superseded: []Memory{{Text: "CI runs the race-detector tests in two slices.", At: at(10, 15)}},
			Current:    Memory{Text: "CI splits the race-detector tests into four slices, balanced by recorded test times.", At: at(11, 18)}},
		{ID: "briefing-cap", Kind: "decision", Query: "How long can the session briefing be?",
			Superseded: []Memory{{Text: "The session briefing is cut at 1,200 characters.", At: at(10, 18)}},
			Current:    Memory{Text: "The session briefing is cut at 1,600 characters, each section within its own budget.", At: at(12, 8)}},
		{ID: "prompt-recall-cap", Kind: "decision", Query: "How many memories does the prompt recall inject at most?",
			Superseded: []Memory{{Text: "The prompt recall injects at most 3 memories within 800 characters.", At: at(10, 24)}},
			Current:    Memory{Text: "The prompt recall injects at most 5 memories within 1,200 characters.", At: at(11, 26)}},
		{ID: "windows-tests", Kind: "state", Query: "Are the Windows tests run in CI?",
			Superseded: []Memory{{Text: "The Windows tests are not run in CI yet; Windows is only compiled.", At: at(10, 6)}},
			Current:    Memory{Text: "CI runs the Windows tests in three PowerShell slices on every change.", At: at(11, 10)}},
	}
}

// Distractors are memories on neighbouring subjects that hold no value of
// any case: they compete for the first places as unrelated memories do in
// a real bank.
func Distractors() []Memory {
	return []Memory{
		{Text: "Releases are signed with minisign; the public key is in the repository.", At: at(10, 9)},
		{Text: "CI runs gitleaks on every push to find secrets in the history.", At: at(10, 21)},
		{Text: "The bank's retain strategies ask for every fact in English.", At: at(10, 27)},
		{Text: "A pull request changing only documentation skips the Windows tests and the native chains.", At: at(11, 4)},
		{Text: "The dashboard reads the local metrics index, never the server directly.", At: at(11, 14)},
		{Text: "Hooks never block the coding tool: they exit 0 within their time budget.", At: at(11, 21)},
	}
}
