#!/bin/sh
# block-3 spike: wrapper inside the plugin root, execs the absolute target
exec python3 /tmp/vibe-spike/probe_mcp.py "$@"
