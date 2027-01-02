package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Barben360/backsight/internal/config"
	consentpkg "github.com/Barben360/backsight/internal/consent"
	"github.com/Barben360/backsight/internal/fsutil"
	"github.com/Barben360/backsight/internal/hindsight"
	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/retain"
	"github.com/Barben360/backsight/internal/server"
	"github.com/Barben360/backsight/internal/setup"
	"github.com/Barben360/backsight/internal/state"
	"github.com/Barben360/backsight/internal/token"
)

// tokenResult is what --json says: never the token, which holds the key.
type tokenResult struct {
	URL      string `json:"url"`
	Bank     string `json:"bank"`
	ServerID string `json:"server_id"`
	Written  string `json:"written"`
}

// clientURL is the API address other PCs use: the private address the
// server is exposed on, at its API port. A loopback server has none.
func clientURL(cfg config.Config) (string, error) {
	if cfg.Network.Exposure != "private" {
		return "", &output.Error{Code: output.Usage, Message: "the server listens on 127.0.0.1 only, so no other PC can reach it: run backsight server expose --private <ip> first"}
	}
	port, err := cfg.APIPort()
	if err != nil {
		return "", blocked(err)
	}
	return "http://" + net.JoinHostPort(cfg.Network.BindIP, strconv.Itoa(port)), nil
}

// tokenOut refuses a token output that is not a person's: the token holds
// the API key, so it goes to a file or to a terminal, never to a pipe or
// an agent's transcript.
func tokenOut(e *env, out string) error {
	if out == "" && (e.json || !stdoutIsTerminal()) {
		return &output.Error{Code: output.Usage, Message: "the token holds the API key: write it with --out FILE"}
	}
	return tokenFileRefusal(out)
}

// tokenFileRefusal refuses an --out that is a symlink or not a regular
// file: the token would replace what another user's link points to (a
// file of yours, or one in a synced folder).
func tokenFileRefusal(out string) error {
	if out == "" {
		return nil
	}
	if err := fsutil.RegularOrAbsent(out); err != nil {
		return &output.Error{Code: output.Usage, Message: "--out: " + err.Error() + ": give the real path of a file of yours; nothing was written"}
	}
	return nil
}

// onTerminal is writeToken's where for a token printed to the terminal.
const onTerminal = "the terminal"

// writeToken writes the encoded token to out (atomically, private from
// its first byte: fsutil.WritePrivateNoFollow; an
// existing regular file replaced, a symlink refused) or, with no out, prints it to a terminal; where
// says which.
func writeToken(e *env, tok token.Token, out string) (where string, err error) {
	if err := tokenOut(e, out); err != nil {
		return "", err
	}
	if out == "" {
		if _, err := fmt.Fprintln(e.stdout, token.Encode(tok)); err != nil {
			return "", blocked(err)
		}
		return onTerminal, nil
	}
	if abs, err := filepath.Abs(out); err == nil {
		out = abs
	}
	if err := fsutil.WritePrivateNoFollow(out, []byte(token.Encode(tok)+"\n")); errors.Is(err, fsutil.ErrNotRegular) {
		return "", tokenFileRefusal(out)
	} else if err != nil {
		return "", blocked(err)
	}
	return out, nil
}

func newServerTokenCmd(e *env) *cobra.Command {
	var out string
	var rotate, plan bool
	cmd := &cobra.Command{
		Use:   "token",
		Short: "Write the connection token other PCs join this server with (it holds the API key)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if plan && !rotate {
				return &output.Error{Code: output.Usage, Message: "--plan previews --rotate: server token alone changes nothing on the server"}
			}
			cfg, sec, err := loadServerConfig()
			if err != nil {
				return err
			}
			if err := requireLocal(cfg, "server token"); err != nil {
				return err
			}
			if plan && sec.PendingConsentRotation != nil {
				return pendingConsentError(sec.PendingConsentRotation)
			}
			url, err := clientURL(cfg)
			if err != nil {
				return err
			}
			if err := tokenOut(e, out); err != nil {
				return err
			}
			var rt server.Runtime
			if rotate {
				// Docker in its own process group: a second Ctrl-C must not
				// kill the rollback's docker compose up.
				rt = ownGroupRuntime(cfg)
				if err := pinGuard(cfg, rt); err != nil {
					return err
				}
				if plan {
					p := rotatePlan(cfg, url, out)
					return e.emit("server token", p, p.text)
				}
			}
			d, home, err := machine()
			if err != nil {
				return err
			}
			// server.lock either way: no token on a key a running rotation
			// rolls back, no two first server ids. A rotation or recovery also
			// holds the maintenance lock: hooks queue and jobs skip while the
			// server restarts on another key.
			var unlock func()
			if rotate || sec.PendingConsentRotation != nil {
				unlock, _, err = serverMaintenanceLock(d, "server token --rotate")
			} else {
				unlock, err = serverLock(d, "server token")
			}
			if err != nil {
				return err
			}
			defer unlock()
			// Again under the lock: another command may have changed them.
			if cfg, sec, err = loadServerConfig(); err != nil {
				return err
			}
			ctx := cmd.Context()
			if sec.PendingConsentRotation != nil {
				_, _, recoveryErr := recoverPendingRotation(context.WithoutCancel(ctx), d, home, cfg)
				if recoveryErr != nil {
					return recoveryErr
				}
				return &output.Error{Code: output.RolledBack, Resume: "backsight server token",
					Message: "the interrupted consent credential rotation was recovered: the previous key, LLM configuration and consent record are healthy again; no token was issued, rerun backsight server token"}
			}
			if err := requireConsentState(d, cfg, sec); err != nil {
				return err
			}
			if sec.APIKey == "" {
				return needSecrets([]string{"api_key"}, "backsight server token")
			}
			// The server id first, on the current key: a server that does not
			// answer leaves the key as it is. server install's warning says
			// this command writes a missing id.
			id, v, err := serverIdentity(ctx, cfg, sec)
			if err != nil {
				return err
			}
			if err := bindConsentServerID(d, id); err != nil {
				return err
			}
			if rotate {
				if err := ownProject(ctx, rt); err != nil { // issue #144
					return err
				}
				if sec, v, err = rotateKey(ctx, d, cfg, sec); err != nil {
					return err
				}
			}
			if err := requireConsentState(d, cfg, sec); err != nil {
				return err
			}
			st, err := state.Load(d.StateFile())
			if err != nil {
				return blocked(err)
			}
			tok, err := connectionToken(cfg, url, sec, id, v, st.Consent)
			if err != nil {
				return err
			}
			where, err := writeToken(e, tok, out)
			if err != nil {
				if rotate {
					return redacted(fmt.Errorf("the API key was rotated, but the token could not be written (%s): run backsight server token --out FILE to write it", err.Error()), sec)
				}
				return redacted(err, sec)
			}
			res := tokenResult{URL: url, Bank: cfg.Server.Bank, ServerID: id, Written: where}
			return e.emit("server token", res, func() string {
				text := tokenText(res, rotate)
				if tok.Consent != nil {
					text += "This server extracts with a Mistral Public Preview model: the other PC needs backsight v" + server.Mistral5MinVersion + " or newer, and connect asks there to accept the Public Preview terms.\n"
				}
				return text
			})
		},
	}
	cmd.Flags().StringVar(&out, "out", "", "write the token to this file "+privateNote(runtime.GOOS)+" instead of the terminal")
	cmd.Flags().BoolVar(&rotate, "rotate", false, "give the server a new API key first: every token handed out before stops working")
	cmd.Flags().BoolVar(&plan, "plan", false, "with --rotate: say what the rotation would do, changing nothing")
	return setLook(cmd, lookPlain) // the token is a secret meant to be captured
}

func tokenText(r tokenResult, rotated bool) string {
	text := ""
	if rotated {
		text = "API key rotated: the server uses the new one, and so does this PC (hooks and jobs read it on each run, open sessions at their next memory call); every other PC joins again with the new token.\n"
	}
	where := "written to " + r.Written
	if r.Written == onTerminal {
		where = "printed above"
	}
	return text + fmt.Sprintf("connection token for %s (bank %s, server %s) %s.\n"+
		"It holds the API key: carry it to the other PC yourself, never through a chat or a shared folder.\n", r.URL, r.Bank, r.ServerID, where)
}

// tokenPlan is what --rotate --plan says it would do, in order.
type tokenPlan struct {
	Plan  bool     `json:"plan"`
	URL   string   `json:"url"`
	Bank  string   `json:"bank"`
	Steps []string `json:"steps"`
	Note  string   `json:"note"`
}

func rotatePlan(cfg config.Config, url, out string) tokenPlan {
	dest := "print the new token to this terminal"
	if out != "" {
		dest = "write the new token to " + out + " " + privateNote(runtime.GOOS)
	}
	return tokenPlan{Plan: true, URL: url, Bank: cfg.Server.Bank, Note: "every token handed out before would stop working", Steps: []string{
		"give the server a new API key in secrets.toml",
		"render the server's files in " + cfg.Server.ComposeDir + " again and restart it",
		"check its health on the new key (on failure: the old key back, the server restarted on it)",
		dest,
	}}
}

func (p tokenPlan) text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "would rotate the API key of %s (bank %s):\n", p.URL, p.Bank)
	for _, s := range p.Steps {
		fmt.Fprintf(&b, "  - %s\n", s)
	}
	return b.String() + p.Note + "\n"
}

// connectionToken is the token other PCs join with. Preview issuance fails
// closed without the exact active acknowledgment; ordinary issuance keeps
// the legacy bst1 wire form and refuses a stale active Preview record.
func connectionToken(cfg config.Config, url string, sec config.Secrets, id string, v hindsight.Version, active *consentpkg.Record) (token.Token, error) {
	preview := config.IsMistral5Model(cfg.LLM.Model)
	if !preview && active != nil {
		return token.Token{}, consentScopeMismatch("the configuration switched away from Preview but the active consent record is still present")
	}
	if preview {
		if active == nil || active.HostID == "" || active.ConsentEpoch == "" || !active.Acknowledged {
			return token.Token{}, consentScopeMismatch("the Mistral Public Preview scope has no complete active acknowledgment")
		}
		desired := setup.NewPreviewScope(cfg.LLM.Provider, cfg.LLM.Model, cfg.LLM.BaseURL, active.HostID, active.ServerID, active.ConsentEpoch)
		if !active.SameScope(desired) {
			return token.Token{}, consentScopeMismatch("the token's native LLM scope does not match the active acknowledgment")
		}
	}
	tok := token.Token{URL: url, Bank: cfg.Server.Bank, APIKey: sec.APIKey, UIURL: uiURL(cfg), HindsightVersion: v.APIVersion, ServerID: id,
		LLM: token.LLM{Provider: cfg.LLM.Provider, Model: cfg.LLM.Model, Currency: cfg.LLM.Currency,
			PriceInput: cfg.LLM.PriceInput, PriceCached: cfg.LLM.PriceCached, PriceOutput: cfg.LLM.PriceOutput}}
	if preview {
		tok.Consent = &token.ConsentMetadata{ConsentEpoch: active.ConsentEpoch, TermsVersion: active.TermsVersion, Kind: active.Kind, NoticeURL: active.NoticeURL}
	}
	return tok, nil
}

// serverIdentity is the server's id (written now if it has none) and its
// version, read on sec's API key.
func serverIdentity(ctx context.Context, cfg config.Config, sec config.Secrets) (string, hindsight.Version, error) {
	cl, err := hindsight.New(cfg.Server.URL, sec.APIKey, 30*time.Second)
	if err != nil {
		return "", hindsight.Version{}, blocked(err)
	}
	id, err := retain.EnsureServerID(ctx, cl, cfg.Server.Bank)
	if err != nil {
		return "", hindsight.Version{}, redacted(fmt.Errorf("reading the server id at %s: %s: check backsight server status", cfg.Server.URL, err.Error()), sec)
	}
	v, err := cl.Version(ctx)
	if err != nil {
		return "", hindsight.Version{}, redacted(fmt.Errorf("reading the server version at %s: %s", cfg.Server.URL, err.Error()), sec)
	}
	return id, v, nil
}
