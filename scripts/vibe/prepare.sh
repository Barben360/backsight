#!/usr/bin/env bash
# In the Vibe test container (run.sh starts it): a throwaway backsight home
# and VIBE_HOME, a client of the scratch server, the fake model running and
# Vibe pointed at it, then the given command. The backsight plugin is NOT
# installed here: the chain's setup step installs it, as a user would.
set -euo pipefail
: "${VIBE_HOME:?}"
export PATH=$HOME/bin:$PATH
# DEFAULT_HOME=1: no BACKSIGHT_HOME — backsight's home is the XDG default
# under HOME, where the server Vibe starts resolves it again from the
# forwarded HOME (block 10, scripts/vibe/default_home.sh).
if [ "${DEFAULT_HOME:-}" = 1 ]; then
  unset BACKSIGHT_HOME
  bs_config="$HOME/.config/backsight"
else
  : "${BACKSIGHT_HOME:?}"
  bs_config="$BACKSIGHT_HOME/config"
fi
mkdir -p "$HOME/bin" "$bs_config" "$VIBE_HOME" "$HOME/work" /out/model
fake_port=18080

# backsight: a client of the scratch server (or of none: NO_SERVER).
if [ -f /opt/in/backsight/config/secrets.toml ]; then
  cp /opt/in/backsight/config/secrets.toml "$bs_config/"
fi
cat > "$bs_config/config.toml" <<TOML
schema_version = 1
[server]
url = "${BS_SERVER_URL:-http://127.0.0.1:9}"
bank = "vibe"
mode = "remote"
project = "bs-vibe"
[llm]
provider = "mock"
model = "mock-model"
TOML
cp /opt/bs-build/backsight "$HOME/bin/backsight"

# The fake model, and Vibe pointed at it. The approval policy stays
# accept-edits (the default): setup writes the [tools.backsight_*] keys
# that let the memory tools run headless, and the chain proves that path.
python3 /opt/harness/fake_model.py --addr "127.0.0.1:$fake_port" --log /out/model > /out/fake-model.log 2>&1 &
# Wait for the fake model to answer before the command runs: a turn
# started before it listens fails with a connection error, not with the
# chain's own FAIL line (review round 1, NIT 3).
ready=
for _ in $(seq 1 50); do
  if curl -sf -o /dev/null "http://127.0.0.1:$fake_port/v1/models"; then
    ready=1
    break
  fi
  sleep 0.2
done
[ -n "$ready" ] || { echo "the fake model never answered on port $fake_port: $(tail -n 5 /out/fake-model.log)" >&2; exit 1; }
cat > "$VIBE_HOME/config.toml" <<TOML
active_model = "fake"
enable_telemetry = false
enable_update_checks = false
enable_model_catalog = false
enable_otel = false
enable_connectors = false
default_approval_policy = "accept-edits"

[[providers]]
name = "fake"
api_base = "http://127.0.0.1:$fake_port/v1"
api_key_env_var = "FAKE_API_KEY"

[models.fake]
name = "fake-model"
provider = "fake"
alias = "fake"
TOML
cp "$VIBE_HOME/config.toml" /out/config-start.toml
cd "$HOME/work"
git init -q . 2>/dev/null || true
exec "$@"
