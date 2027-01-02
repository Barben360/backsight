package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/paths"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
)

// stdin and stdinIsTerminal are replaced by tests.
var (
	stdin           io.Reader = os.Stdin
	stdinIsTerminal           = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }
)

func newSecretCmd(e *env) *cobra.Command {
	cmd := &cobra.Command{Use: "secret", Short: "List and set secrets (values are never shown)", Args: cobra.NoArgs}
	cmd.AddCommand(newSecretListCmd(e), newSecretSetCmd(e))
	return setLook(cmd, lookPlain)
}

func newSecretListCmd(e *env) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "Show which secrets are set",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			d, home, err := machine()
			if err != nil {
				return err
			}
			s, err := config.LoadSecrets(d.SecretsFile())
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return &output.Error{Code: output.Blocked, Message: err.Error()}
			}
			cfg, err := config.Load(d.ConfigFile(), d, home)
			if errors.Is(err, os.ErrNotExist) {
				cfg = config.Default(d, home) // what server install would use
			} else if err != nil {
				return &output.Error{Code: output.Blocked, Message: err.Error()}
			}
			list := secretStates(s, config.RequiredSecrets(cfg))
			rec, err := setup.Load(d.SetupFile())
			if err != nil {
				return &output.Error{Code: output.Blocked, Message: err.Error()}
			}
			st, err := state.Load(d.StateFile())
			if err != nil {
				return &output.Error{Code: output.Blocked, Message: err.Error()}
			}
			previewRequired, previewConfirmed, previewScope, _, err := previewScopeForState(cfg, rec, &st)
			if err != nil {
				return &output.Error{Code: output.Blocked, Message: err.Error()}
			}
			answerID, _ := setup.IdentityForConfig(cfg.LLM)
			for i := range list {
				if list[i].Name != "llm_api_key" {
					continue
				}
				list[i].CurrentAnswerID = answerID
				list[i].PreviewRequired, list[i].PreviewConfirmed, list[i].PreviewScope = previewRequired, previewConfirmed, previewScope
				if rec != nil && rec.LLMKey != nil {
					list[i].ScopeSHA256 = rec.LLMKey.ScopeSHA256
					list[i].ScopeConfirmed = rec.LLMKey.Confirmed
					list[i].ScopeRecorded = true
				}
			}
			return e.emit("secret list", list, func() string {
				var b strings.Builder
				for _, st := range list {
					state := "not set"
					if st.Set {
						state = "set"
					}
					if st.Required {
						state += " (required)"
					}
					fmt.Fprintf(&b, "%-16s %s\n", st.Name, state)
				}
				return b.String()
			})
		},
	}
}

type secretState struct {
	Name     string `json:"name"`
	Set      bool   `json:"set"`
	Required bool   `json:"required"`
	// LLM-key scope metadata is non-secret and used by the read-only SSH probe.
	ScopeSHA256     string `json:"scope_sha256,omitempty"`
	ScopeConfirmed  bool   `json:"scope_confirmed,omitempty"`
	ScopeRecorded   bool   `json:"scope_recorded,omitempty"`
	CurrentAnswerID string `json:"current_answer_id,omitempty"`
	// Preview metadata is non-secret scope only: never a key, its
	// fingerprint, or the user's acknowledgment bit.
	PreviewRequired  bool               `json:"preview_required,omitempty"`
	PreviewConfirmed bool               `json:"preview_confirmed,omitempty"`
	PreviewScope     *consentpkg.Record `json:"preview_scope,omitempty"`
}

// previewScopeForState builds the current Preview scope in memory. It never
// saves the bootstrap host id, so a read-only probe or a refusal writes nothing.
func previewScopeForState(cfg config.Config, rec *setup.Record, st *state.State) (required, confirmed bool, scope *consentpkg.Record, hostID string, err error) {
	if !config.IsMistral5Model(cfg.LLM.Model) {
		return false, false, nil, "", nil
	}
	if cfg.Server.Mode == "remote" { // the host's scope, accepted when this PC joined it
		serverID := ""
		if st.RemoteServer != nil {
			serverID = st.RemoteServer.ID
		}
		current, ok := rec.ClientPreviewScope(serverID, cfg.LLM.Provider, cfg.LLM.Model)
		return true, ok, &current, "", nil
	}
	hostID, err = st.EnsureConsentHostID()
	if err != nil {
		return false, false, nil, "", err
	}
	var recorded *consentpkg.Record
	if rec != nil {
		if current, ok := rec.PreviewConsents[hostID]; ok {
			recorded = &current
		}
	}
	epoch, serverID := "", ""
	if recorded != nil {
		epoch, serverID = recorded.ConsentEpoch, recorded.ServerID
	}
	current := setup.NewPreviewScope(cfg.LLM.Provider, cfg.LLM.Model, cfg.LLM.BaseURL, hostID, serverID, epoch)
	return true, rec.PreviewConsentConfirmed(hostID, current), &current, hostID, nil
}

// confirmPreviewScope saves an accepted scope and its bootstrap host id before
// the caller changes config or secrets. An unchanged scope keeps its epoch;
// every provider/model/endpoint/terms change generates a fresh one.
func confirmPreviewScope(d paths.Dirs, command string, cfg config.Config, rec *setup.Record, hostID, epoch string) (consentpkg.Record, error) {
	if hostID == "" {
		return consentpkg.Record{}, errors.New("the Preview consent host id is empty")
	}
	if rec == nil {
		rec = &setup.Record{SchemaVersion: setup.RecordVersion, Finished: true, Answers: map[string]string{}, Steps: []setup.Step{}}
	}
	previous, hadPrevious := rec.PreviewConsents[hostID]
	st, err := state.Load(d.StateFile())
	if err != nil {
		return consentpkg.Record{}, err
	}
	// The active host record wins over a stale setup intent: an epoch from
	// an interrupted rotation was never activated and must not be reused.
	if st.Consent != nil && st.Consent.HostID == hostID {
		previous, hadPrevious = *st.Consent, true
	}
	epochGiven := epoch != ""
	serverID := previous.ServerID
	if !epochGiven && hadPrevious {
		epoch = previous.ConsentEpoch
	}
	scope := setup.NewPreviewScope(cfg.LLM.Provider, cfg.LLM.Model, cfg.LLM.BaseURL, hostID, serverID, epoch)
	if !epochGiven && (!hadPrevious || !previous.Acknowledged || !previous.SameScope(scope)) {
		fresh, err := consentpkg.NewConsentEpoch()
		if err != nil {
			return consentpkg.Record{}, err
		}
		scope.ConsentEpoch = fresh
	}
	rec.ConfirmPreviewConsent(hostID, scope)
	scope.Acknowledged = true
	if err := state.Update(d, command, func(st *state.State) error {
		st.ConsentHostID = hostID
		return nil
	}); err != nil {
		return consentpkg.Record{}, err
	}
	if err := rec.Save(d.SetupFile()); err != nil {
		return consentpkg.Record{}, err
	}
	return scope, nil
}

func secretStates(s config.Secrets, required map[string]bool) []secretState {
	var list []secretState
	for name, set := range s.Names() {
		list = append(list, secretState{Name: name, Set: set, Required: required[name]})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}

// confirmLLMKeyScope saves the current non-secret provider-key scope. An
// existing setup run is preserved; a missing record becomes only a finished,
// empty scope record, never resumable or undoable setup work.
func confirmLLMKeyScope(d paths.Dirs, cfg config.Config, rec *setup.Record) error {
	if rec == nil {
		rec = &setup.Record{SchemaVersion: setup.RecordVersion, Finished: true, Answers: map[string]string{}, Steps: []setup.Step{}}
	}
	answerID, _ := setup.IdentityForConfig(cfg.LLM)
	rec.ConfirmLLMKey(answerID, cfg.LLM.BaseURL)
	return rec.Save(d.SetupFile())
}

// scopeFirstLLMKey is confirmLLMKeyScope before any config.toml: the key is
// for the provider a stopped setup was given, if one was. Otherwise nobody
// has named one yet: the scope stays unrecorded, and the install records it
// once the key passes its provider's check.
func scopeFirstLLMKey(d paths.Dirs, home string, rec *setup.Record) error {
	switch {
	case rec == nil:
		return nil
	case !rec.Finished && rec.Answers["provider"] != "":
		// Named as it will be once those answers are a config.toml.
		cfg, err := config.Parse(setupConfig(rec.Answers), d.ConfigFile(), d, home)
		if err != nil {
			return err
		}
		return confirmLLMKeyScope(d, cfg, rec)
	default:
		rec.LLMKey = nil
	}
	return rec.Save(d.SetupFile())
}

// needLLMKeyConfirmation asks for a deliberate key reconfirmation after the
// provider identity or endpoint host changed. It names no key material.
func needLLMKeyConfirmation(resume string) *output.Error {
	return &output.Error{Code: output.NeedsUser, Secrets: []string{"llm_api_key"}, Resume: resume,
		Message: "the LLM provider or endpoint scope is not confirmed; run backsight secret set llm_api_key, then rerun " + resume,
		Actions: []output.Action{{Kind: "run_as_user", Cmd: "backsight secret set llm_api_key", Why: "the provider identity or endpoint host changed, so the key must be reconfirmed for this scope"}}}
}

func newSecretSetCmd(e *env) *cobra.Command {
	var fromEnv, fromFile string
	cmd := &cobra.Command{
		Use:   "set <name>",
		Short: "Set a secret from a terminal prompt, a pipe, --from-env or --from-file",
		Long: "The value is never an argument: type it at the prompt (no echo), pipe it on stdin " +
			"(first line), or name an environment variable or a file.",
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(_ *cobra.Command, args []string) error {
			name := args[0]
			if name == "backup_identity" {
				// A list of keys, the older ones reading older backups: one
				// line set here would drop them, with no copy kept.
				return &output.Error{Code: output.Usage, Message: "backup_identity is set with backsight backup identity import (it keeps every key, the ones that read older backups included), or made by backsight backup identity rotate; nothing was changed"}
			}
			if fromEnv != "" && fromFile != "" {
				return &output.Error{Code: output.Usage, Message: "use --from-env or --from-file, not both"}
			}
			value, err := readSecret(e, name, fromEnv, fromFile)
			if err != nil {
				return err
			}
			if value == "" {
				return &output.Error{Code: output.Usage, Message: "empty value: nothing saved"}
			}
			d, home, err := machine()
			if err != nil {
				return err
			}
			if err := config.UpdateSecrets(d.SecretsFile(), func(s *config.Secrets) error { return s.Set(name, value) }); err != nil {
				code := output.Blocked
				if strings.HasPrefix(err.Error(), "unknown secret") {
					code = output.Usage
				}
				return &output.Error{Code: code, Message: err.Error()}
			}
			if name == "llm_api_key" {
				cfg, cfgErr := config.Load(d.ConfigFile(), d, home)
				if cfgErr != nil && !errors.Is(cfgErr, os.ErrNotExist) {
					return &output.Error{Code: output.Blocked, Message: cfgErr.Error()}
				}
				rec, err := setup.Load(d.SetupFile())
				if err != nil {
					return &output.Error{Code: output.Blocked, Message: err.Error()}
				}
				if cfgErr != nil {
					err = scopeFirstLLMKey(d, home, rec)
				} else {
					err = confirmLLMKeyScope(d, cfg, rec)
				}
				if err != nil {
					return &output.Error{Code: output.Blocked, Message: err.Error()}
				}
			}
			out := map[string]string{"name": name, "file": d.SecretsFile()}
			// A setup run that stopped goes on from where it stopped.
			if rec, err := setup.Load(d.SetupFile()); err == nil && rec != nil && !rec.Finished {
				out["next"] = setupResume
			}
			return e.emit("secret set", out, func() string {
				text := name + " saved in " + d.SecretsFile() + "\n"
				if out["next"] != "" {
					text += "then run: " + out["next"] + "\n"
				}
				return text
			})
		},
	}
	cmd.Flags().StringVar(&fromEnv, "from-env", "", "read the value from this environment variable")
	cmd.Flags().StringVar(&fromFile, "from-file", "", "read the value from the first line of this file")
	return cmd
}

func readSecret(e *env, name, fromEnv, fromFile string) (string, error) {
	switch {
	case fromEnv != "":
		v, ok := os.LookupEnv(fromEnv)
		v = strings.TrimSpace(v)
		if !ok || v == "" {
			return "", &output.Error{Code: output.Usage, Message: fromEnv + " is not set"}
		}
		return v, nil
	case fromFile != "":
		f, err := os.Open(fromFile)
		if err != nil {
			return "", &output.Error{Code: output.Blocked, Message: err.Error()}
		}
		defer func() { _ = f.Close() }()
		return firstLine(f)
	case stdinIsTerminal():
		fmt.Fprintf(e.stderr, "%s (input hidden): ", name)
		raw, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(e.stderr)
		if err != nil {
			return "", &output.Error{Code: output.Blocked, Message: err.Error()}
		}
		return strings.TrimSpace(string(raw)), nil
	}
	r := bufio.NewReader(stdin)
	if _, err := r.Peek(1); errors.Is(err, io.EOF) {
		// No terminal and nothing at all on stdin: Claude Code's `!` runs a
		// command that way, so there was no prompt to type into (issue 59).
		return "", &output.Error{Code: output.NeedsUser, Message: "no terminal to prompt in and nothing on stdin: nothing saved. " +
			"Run backsight secret set " + name + " in a terminal of your own (not with ! in Claude Code), or pipe the value from your password manager",
			Actions: []output.Action{{Kind: "run_as_user", Cmd: "backsight secret set " + name, Why: "type the value at a hidden prompt, in a terminal outside the agent session"}}}
	}
	return firstLine(r)
}

func firstLine(r io.Reader) (string, error) {
	line, err := bufio.NewReader(io.LimitReader(r, 64<<10)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", &output.Error{Code: output.Blocked, Message: err.Error()}
	}
	return strings.TrimSpace(line), nil
}
