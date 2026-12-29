#!/usr/bin/env python3
"""Probe MCP stdio server for the Mistral Vibe spike (v2).

Tools mirror backsight's real four (memory_search/read/store/credit), each
declaring the optional _backsight_session field the pre_tool hook injects;
plus strict_tool (schema WITHOUT the field, to capture the runtime's strict
re-validation denial) and failing_tool (returns a JSON-RPC error, to capture
a post_tool payload with tool_status=failure).
Logs every incoming message to /tmp/vibe-spike/mcp-messages.jsonl.
"""
import json
import os
import sys

LOG = '/tmp/vibe-spike/mcp-messages.jsonl'

SESSION_FIELD = {'_backsight_session': {'type': 'string'}}


def schema(props):
    p = dict(props)
    p.update(SESSION_FIELD)
    return {'type': 'object', 'properties': p}


TOOLS = [
    {
        'name': 'memory_search',
        'description': 'Search the memory (probe)',
        'inputSchema': schema({'query': {'type': 'string'}}),
        'annotations': {'readOnlyHint': True},
    },
    {
        'name': 'memory_read',
        'description': 'Read one memory (probe)',
        'inputSchema': schema({'id': {'type': 'string'}}),
        'annotations': {'readOnlyHint': True},
    },
    {
        'name': 'memory_store',
        'description': 'Store a fact (probe)',
        'inputSchema': schema({'fact': {'type': 'string'}}),
        'annotations': {'destructiveHint': False, 'openWorldHint': False},
    },
    {
        'name': 'memory_credit',
        'description': 'Credit memories (probe)',
        'inputSchema': schema({'ids': {'type': 'array', 'items': {'type': 'string'}}}),
        'annotations': {'destructiveHint': False, 'openWorldHint': False},
    },
    {
        'name': 'strict_tool',
        'description': 'Schema WITHOUT the session field (probe)',
        'inputSchema': {'type': 'object', 'properties': {'query': {'type': 'string'}}},
    },
    {
        'name': 'failing_tool',
        'description': 'Always fails (probe)',
        'inputSchema': schema({}),
    },
]


def log(obj):
    with open(LOG, 'a') as f:
        f.write(json.dumps(obj) + '\n')


def send(obj):
    sys.stdout.write(json.dumps(obj) + '\n')
    sys.stdout.flush()


def main():
    log({'direction': 'process-env', 'getcwd': os.getcwd(), 'pid': os.getpid(), 'env': dict(os.environ)})
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            msg = json.loads(line)
        except Exception:
            log({'direction': 'in-unparseable', 'line': line})
            continue
        log({'direction': 'in', 'message': msg})
        method = msg.get('method')
        mid = msg.get('id')
        if method is None:
            continue
        if method == 'initialize':
            params = msg.get('params') or {}
            send({'jsonrpc': '2.0', 'id': mid, 'result': {
                'protocolVersion': params.get('protocolVersion', '2025-06-18'),
                'capabilities': {'tools': {}},
                'serverInfo': {'name': 'probe', 'version': '0.2.0'},
            }})
        elif method == 'notifications/initialized':
            pass
        elif method == 'tools/list':
            send({'jsonrpc': '2.0', 'id': mid, 'result': {'tools': TOOLS}})
        elif method == 'tools/call':
            name = (msg.get('params') or {}).get('name', '')
            if name == 'failing_tool':
                send({'jsonrpc': '2.0', 'id': mid,
                      'error': {'code': -32000, 'message': 'probe failure: deliberate error'}})
            else:
                send({'jsonrpc': '2.0', 'id': mid, 'result': {
                    'content': [{'type': 'text', 'text': 'probe result for ' + name}],
                }})
        elif method == 'ping':
            send({'jsonrpc': '2.0', 'id': mid, 'result': {}})
        else:
            if mid is not None:
                send({'jsonrpc': '2.0', 'id': mid,
                      'error': {'code': -32601, 'message': 'unknown method ' + str(method)}})


if __name__ == '__main__':
    main()
