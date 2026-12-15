# shellcheck shell=bash
# Helpers shared by the scenarios that drive Codex's TUI in the container
# (record.sh, memories.sh, checks.sh): the TUI runs in tmux session t.
export TERM=xterm-256color

log() { echo "codex harness: $*" >&2; }
tui() { # tui [codex args...]: a new TUI in session t
  tmux kill-server 2>/dev/null || true
  tmux new-session -d -s t -x 220 -y 50 "codex --no-daemon $*; sleep 3600"
}
screen() { tmux capture-pane -p -t t -S -200; }
shot() { screen | grep -v '^\s*$' > "$1"; } # shot <file>: the screen, blank lines dropped
wait_for() { # wait_for <fixed text> [tries of 0.5 s]
  local i
  for ((i = 0; i < ${2:-60}; i++)); do
    screen | grep -qF -- "$1" && return 0
    sleep 0.5
  done
  log "timed out waiting for: $1"
  screen | grep -v '^\s*$' | tail -30 >&2
  return 1
}
paste() { tmux load-buffer "$1"; tmux paste-buffer -t t; sleep 0.5; tmux send-keys -t t Enter; }
slash() { tmux send-keys -t t -l "$1"; sleep 0.5; tmux send-keys -t t Enter; }
# prompt <file> <text> <steps json>: a prompt carrying a fake-model script.
prompt() { mkdir -p /tmp/prompts; printf '%s <<fake %s>>' "$2" "$3" > "/tmp/prompts/$1"; }
quiet() { "$@" < /dev/null > /dev/null 2>&1; }
# picked: the number of the option the menu on screen has selected.
picked() { screen | sed -n 's/^› \([0-9]\)\. .*/\1/p' | tail -1; }
# choose <n>: confirm option n of the menu on screen. Codex draws its first
# menu shortly before it listens, and drops the keys sent in between: Enter
# is sent only once a key has moved the selection and n is the one selected.
choose() {
  local try i key at now heard=0
  at=$(picked)
  for ((try = 0; try < 10; try++)); do
    if [ "$heard" = 1 ] && [ "$at" = "$1" ]; then
      tmux send-keys -t t Enter
      return 0
    fi
    key=Down
    [ "${at:-0}" -le "$1" ] || key=Up
    tmux send-keys -t t "$key"
    for ((i = 0; i < 10; i++)); do
      now=$(picked)
      if [ -n "$now" ] && [ "$now" != "$at" ]; then
        [ -z "$at" ] || heard=1
        at=$now
        break
      fi
      sleep 0.2
    done
  done
  log "the menu did not select option $1"
  screen | grep -v '^\s*$' | tail -30 >&2
  return 1
}
# trust_all: a new TUI; trust every hook it asks about; leaves it open.
trust_all() {
  tui
  if wait_for "Hooks need review" 20 2>/dev/null; then
    choose 2 # Trust all and continue
  fi
  wait_for "Ask Codex to do anything"
}
