package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/output"
	"github.com/Barben360/backsight/internal/token"
)

func TestTokenInTextMasksBothPrefixes(t *testing.T) {
	body := strings.Repeat("Ab3dE5gH9k", 5)
	for _, prefix := range []string{token.Prefix, "bst2."} {
		secret := prefix + body
		for name, mask := range map[string]func(string) string{
			"text":     maskTokenText,
			"error":    func(s string) string { return maskTokens(errors.New(s)).Error() },
			"reported": func(s string) string { return maskReported(errors.New(s)).Error() },
		} {
			out := mask("leak " + secret)
			if strings.Contains(out, body) || !strings.Contains(out, prefix+"[redacted]") {
				t.Errorf("%s %s: %q", prefix, name, out)
			}
		}
		if !looksLikeToken("  " + secret + "\n") {
			t.Errorf("looksLikeToken refused %s", prefix)
		}
	}
}

func TestTokenInTextRefusesV2InstallArguments(t *testing.T) {
	secret := "bst2." + strings.Repeat("Ab3dE5gH9k", 5)
	for _, f := range []sshInstallFlags{{private: secret}, {answers: []string{"ack_preview=" + secret}}} {
		err := refuseTokenArgs(f)
		if err == nil || strings.Contains(err.Error(), secret) {
			t.Errorf("refuseTokenArgs(%+v): %v", f, err)
		}
	}
}

func TestConnectRefusesATokenArgumentV2(t *testing.T) {
	home := isolate(t)
	tok := joinableHost(t)
	encoded := token.Encode(tok)
	v2 := "bst2." + strings.TrimPrefix(encoded, token.Prefix)
	before := treeOf(t, home)
	for _, args := range [][]string{
		{"connect", "--token", v2},
		{"connect", "--token=" + v2, "--json"},
		{"connect", v2, "--plan"},
		{"connect", "--token-file", v2},
	} {
		code, out, errOut := run(t, args...)
		if code != output.Usage || leaked(out+errOut, tok) || !strings.Contains(out+errOut, "--token-file F") || !strings.Contains(out+errOut, "backsight server token --rotate") {
			t.Errorf("%v: exit %d\n%s%s", args, code, out, errOut)
		}
	}
	if len(bankCalls) != 0 || refusedCalls.Load() != 0 {
		t.Errorf("the server was called: %v", bankCalls)
	}
	sameTree(t, before, treeOf(t, home))
}
