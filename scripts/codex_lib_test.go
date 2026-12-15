package scripts

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/Barben360/backsight/internal/testtool"
)

// codexMenu runs a script after sourcing codex/lib.sh, in front of a fake
// Codex: tmux shows the "Hooks need review" menu (its title alone until the
// first key, a half-drawn screen), ignores the first `deaf`
// keys (as Codex does until it listens, just after drawing the menu), then
// moves the selection; Enter closes the menu for the composer. It returns
// the option Enter confirmed ("" for none) and whether the script succeeded.
func codexMenu(t *testing.T, deaf int, script string) (confirmed string, ok bool) {
	t.Helper()
	const fake = `
. "$1/codex/lib.sh"
deaf=$2 menu_at=1 confirmed= drawn=
sleep() { :; }
tmux() {
  case $1 in
    capture-pane)
      if [ -n "$confirmed" ]; then echo "› Ask Codex to do anything"; return; fi
      echo "  Hooks need review"
      [ -n "$drawn" ] || return 0
      for o in "1. Review hooks" "2. Trust all and continue" "3. Continue without trusting"; do
        if [ "${o%%.*}" = "$menu_at" ]; then echo "› $o"; else echo "  $o"; fi
      done ;;
    send-keys)
      shift 3
      drawn=1
      for k in "$@"; do
        if [ "$deaf" -gt 0 ]; then deaf=$((deaf - 1)); continue; fi
        case $k in
          Down) [ "$menu_at" = 3 ] || menu_at=$((menu_at + 1)) ;;
          Up) [ "$menu_at" = 1 ] || menu_at=$((menu_at - 1)) ;;
          Enter) confirmed=$menu_at ;;
        esac
      done ;;
  esac
}
`
	cmd := exec.Command("bash", "-c", fake+script+"\nrc=$?; echo \"confirmed=$confirmed\"; exit $rc", "codex", mustAbs(t, "."), fmt.Sprint(deaf))
	out, err := cmd.Output()
	_, confirmed, found := strings.Cut(strings.TrimSpace(string(out)), "confirmed=")
	if !found {
		t.Fatalf("the script did not finish: %v\n%s", err, out)
	}
	return confirmed, err == nil
}

// A key sent before Codex listens is lost: Enter alone then confirmed
// "1. Review hooks", and the codex-chain job failed at random.
func TestCodexTrustAllSurvivesLostKeys(t *testing.T) {
	testtool.SkipWindows(t, "linux-only: POSIX script")
	for _, deaf := range []int{0, 1, 3} {
		if got, ok := codexMenu(t, deaf, "trust_all"); got != "2" || !ok {
			t.Errorf("%d keys lost: confirmed option %q, ok %v (want 2, true)", deaf, got, ok)
		}
	}
}

func TestCodexChooseConfirmsTheOptionAsked(t *testing.T) {
	testtool.SkipWindows(t, "linux-only: POSIX script")
	for _, want := range []string{"1", "2", "3"} {
		for _, deaf := range []int{0, 1, 3} {
			if got, ok := codexMenu(t, deaf, "choose "+want); got != want || !ok {
				t.Errorf("choose %s, %d keys lost: confirmed %q, ok %v", want, deaf, got, ok)
			}
		}
	}
}

func TestCodexChooseGivesUpWithoutConfirming(t *testing.T) {
	testtool.SkipWindows(t, "linux-only: POSIX script")
	if got, ok := codexMenu(t, 1000, "choose 2"); got != "" || ok {
		t.Errorf("a menu that never answers: confirmed %q, ok %v (want none, false)", got, ok)
	}
}
