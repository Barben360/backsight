#!/usr/bin/env python3
"""Drive backsight's memory server the way another coding tool does
(scripts/vibe/chain.sh's cross-tool check): the same `backsight mcp
--harness <tool>` command that tool's plugin runs, over stdio NDJSON, with
that tool's session identity:

  claude-code   CLAUDE_CODE_SESSION_ID in the server's environment
  codex         each call's _meta.sessionId (params._meta)
  vibe          each call's _backsight_session argument

Usage: mcp_call.py --harness H --session SID [--backsight BIN] CALLS.json
CALLS.json is a JSON array of {"tool": name, "args": {...}, "meta": {...}}
("meta" merges into a codex call's _meta). One JSON line per call on
stdout: {"tool": ..., "isError": bool, "text": ...}. Exit 2 when the
handshake or the transport fails.
"""
import argparse
import json
import os
import queue
import subprocess
import sys
import threading

# Seconds the server may take to answer one message before the transport
# is declared failed: a hung server must fail the chain step, not hang it
# until the job's timeout (review round 1, NIT 2).
LINE_TIMEOUT = 60


def main():
    p = argparse.ArgumentParser()
    p.add_argument('--harness', required=True, choices=['claude-code', 'codex', 'vibe'])
    p.add_argument('--session', required=True)
    p.add_argument('--backsight', default='backsight')
    p.add_argument('calls')
    a = p.parse_args()

    with open(a.calls) as f:
        calls = json.load(f)

    env = dict(os.environ)
    if a.harness == 'claude-code':
        env['CLAUDE_CODE_SESSION_ID'] = a.session
    proc = subprocess.Popen(
        [a.backsight, 'mcp', '--harness', a.harness],
        stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
        env=env, text=True)

    def send(obj):
        proc.stdin.write(json.dumps(obj) + '\n')
        proc.stdin.flush()

    # A pump thread puts the server's lines in a queue: recv waits on the
    # queue with a deadline, where a bare readline() would block forever
    # on a server that never answers.
    lines = queue.Queue()

    def pump():
        for line in proc.stdout:
            lines.put(line)
        lines.put(None)

    threading.Thread(target=pump, daemon=True).start()

    def recv(want):
        while True:
            try:
                line = lines.get(timeout=LINE_TIMEOUT)
            except queue.Empty:
                proc.kill()
                sys.stderr.write('no answer within %ds; server killed\n' % LINE_TIMEOUT)
                sys.exit(2)
            if line is None:
                err = proc.stderr.read()
                sys.stderr.write('server closed stdout; stderr tail: %s\n' % err[-2000:])
                sys.exit(2)
            msg = json.loads(line)
            if msg.get('id') == want:
                return msg

    send({'jsonrpc': '2.0', 'id': 1, 'method': 'initialize', 'params': {
        'protocolVersion': '2025-06-18',
        'capabilities': {},
        'clientInfo': {'name': 'backsight-vibe-chain', 'version': '0'},
    }})
    init = recv(1)
    if 'error' in init:
        sys.stderr.write('initialize refused: %s\n' % json.dumps(init['error']))
        sys.exit(2)
    send({'jsonrpc': '2.0', 'method': 'notifications/initialized'})

    for i, call in enumerate(calls):
        args = dict(call.get('args') or {})
        params = {'name': call['tool'], 'arguments': args}
        if a.harness == 'codex':
            meta = {'sessionId': a.session}
            meta.update(call.get('meta') or {})
            params['_meta'] = meta
        elif a.harness == 'vibe':
            args['_backsight_session'] = a.session
        send({'jsonrpc': '2.0', 'id': 100 + i, 'method': 'tools/call', 'params': params})
        res = recv(100 + i)
        out = {'tool': call['tool']}
        if 'error' in res:
            out['isError'] = True
            out['text'] = json.dumps(res['error'])
        else:
            r = res.get('result') or {}
            out['isError'] = bool(r.get('isError'))
            out['text'] = ''.join(
                c.get('text', '') for c in r.get('content') or [] if isinstance(c, dict))
        print(json.dumps(out))

    proc.stdin.close()
    proc.wait(timeout=15)


if __name__ == '__main__':
    main()
