#!/usr/bin/env python3
"""Deterministic fake OpenAI-compatible server for the Mistral Vibe spike.

Logs every request body to /tmp/vibe-spike/model-requests.jsonl (this captures
the exact tool names the model is offered, the system prompt and where hook
context lands). Response behavior is driven by /tmp/vibe-spike/scenario:
  basic              -> always a plain assistant text, finish_reason stop
  mcp:<substr>       -> first request: a tool_call for the offered tool whose
                        name contains <substr>; second request: plain text
"""
import json
import os
from http.server import BaseHTTPRequestHandler, HTTPServer

BASE = '/tmp/vibe-spike'
LOG = BASE + '/model-requests.jsonl'
COUNT = BASE + '/model-count'
SCENARIO = BASE + '/scenario'


def log(obj):
    with open(LOG, 'a') as f:
        f.write(json.dumps(obj) + '\n')


def next_count():
    n = 0
    if os.path.exists(COUNT):
        n = int(open(COUNT).read().strip() or '0')
    with open(COUNT, 'w') as f:
        f.write(str(n + 1))
    return n


def scenario():
    if os.path.exists(SCENARIO):
        return open(SCENARIO).read().strip()
    return 'basic'


def completion(req, n):
    sc = scenario()
    msg = {'role': 'assistant', 'content': None}
    finish = 'stop'
    if sc == 'search' and n == 0:
        msg = {
            'role': 'assistant',
            'content': None,
            'tool_calls': [{
                'id': 'call_fake_search',
                'type': 'function',
                'function': {'name': 'search_tool_functions',
                             'arguments': '{"mode": "best_match", "query": "memory search store fact"}'},
            }],
        }
        finish = 'tool_calls'
    elif sc == 'search':
        msg['content'] = 'done after search'
    elif sc == 'tscall' and n == 0:
        code = ('async function main() {\n'
                '  const r = await tools.mcp_backsight.memory_search({ query: "spike" });\n'
                '  return r;\n'
                '}')
        msg = {
            'role': 'assistant',
            'content': None,
            'tool_calls': [{
                'id': 'call_fake_ts',
                'type': 'function',
                'function': {'name': 'run_typescript', 'arguments': json.dumps({'code': code})},
            }],
        }
        finish = 'tool_calls'
    elif sc == 'tscall':
        msg['content'] = 'done after tscall'
    elif sc.startswith('call:') and n == 0:
        # call:<tool> [;<argkey>=<argval>] — call tools.mcp_backsight.<tool> via run_typescript
        parts = sc.split(':', 1)[1].split(';')
        tool = parts[0]
        kwargs = {}
        for p in parts[1:]:
            k, _, v = p.partition('=')
            kwargs[k] = v
        args = {'query': 'spike', 'id': 'mem-1', 'fact': 'spike fact', 'ids': ['mem-1']}
        args.update(kwargs)
        code = ('async function main() {\n'
                '  const r = await tools.mcp_backsight.%s(%s);\n'
                '  return r;\n'
                '}' % (tool, json.dumps(args)))
        msg = {
            'role': 'assistant',
            'content': None,
            'tool_calls': [{
                'id': 'call_fake_ts',
                'type': 'function',
                'function': {'name': 'run_typescript', 'arguments': json.dumps({'code': code})},
            }],
        }
        finish = 'tool_calls'
    elif sc.startswith('callfull:') and n == 0:
        # callfull:<group>.<tool>[:<jsonargs>] — call tools.<group>.<tool> via
        # run_typescript (block-3 alias experiment); default args {query:"spike"}
        full = sc.split(':', 1)[1]
        group, _, tool = full.partition('.')
        tool, _, argsjson = tool.partition(':')
        args = argsjson if argsjson else '{\"query\": \"spike\"}'
        code = ('async function main() {\n'
                '  const r = await tools.%s.%s(%s);\n'
                '  return r;\n'
                '}' % (group, tool, args))
        msg = {
            'role': 'assistant',
            'content': None,
            'tool_calls': [{
                'id': 'call_fake_ts',
                'type': 'function',
                'function': {'name': 'run_typescript', 'arguments': json.dumps({'code': code})},
            }],
        }
        finish = 'tool_calls'
    elif sc.startswith('callfull:'):
        msg['content'] = 'done after callfull'
    elif sc.startswith('call:'):
        msg['content'] = 'done after call'
    elif sc == 'spawn' and n == 0:
        # spawn — call tools.agents.spawn via run_typescript (b4 subagent experiment);
        # every later request (the parent's next turn, the child's turns) answers text
        code = ('async function main() {\n'
                '  const r = await tools.agents.spawn({ name: "child1", message: "Say hello and stop.", config_name: "explore" });\n'
                '  return r;\n'
                '}')
        msg = {
            'role': 'assistant',
            'content': None,
            'tool_calls': [{
                'id': 'call_fake_spawn',
                'type': 'function',
                'function': {'name': 'run_typescript', 'arguments': json.dumps({'code': code})},
            }],
        }
        finish = 'tool_calls'
    elif sc == 'spawn':
        msg['content'] = 'done after spawn'
    elif sc == 'nousage':
        msg['content'] = 'no usage chunk scenario'
    elif sc.startswith('mcp:') and n == 0:
        substr = sc.split(':', 1)[1]
        tools = req.get('tools') or []
        name = None
        for t in tools:
            fname = t.get('function', {}).get('name', '')
            if substr in fname:
                name = fname
                break
        if name is None and tools:
            name = tools[0].get('function', {}).get('name')
        if name:
            msg = {
                'role': 'assistant',
                'content': None,
                'tool_calls': [{
                    'id': 'call_fake_1',
                    'type': 'function',
                    'function': {'name': name, 'arguments': '{"query": "spike", "fact": "spike"}'},
                }],
            }
            finish = 'tool_calls'
        else:
            msg['content'] = 'no tool found for ' + substr
    elif sc.startswith('mcp:'):
        msg['content'] = 'done after tool call'
    else:
        msg['content'] = 'hello from the fake model (request %d)' % n
    return {
        'id': 'chatcmpl-fake-%d' % n,
        'object': 'chat.completion',
        'created': 1700000000 + n,
        'model': 'fake-model',
        'choices': [{'index': 0, 'message': msg, 'finish_reason': finish}],
        'usage': {'prompt_tokens': 100, 'completion_tokens': 10, 'total_tokens': 110},
    }


class H(BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def _json(self, code, obj):
        body = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        log({'direction': 'GET', 'path': self.path})
        if self.path.startswith('/v1/models'):
            self._json(200, {'object': 'list', 'data': [{'id': 'fake-model', 'object': 'model', 'created': 1700000000, 'owned_by': 'spike'}]})
        else:
            self._json(404, {'error': {'message': 'not found', 'type': 'invalid_request_error'}})

    def do_POST(self):
        n_bytes = int(self.headers.get('Content-Length', 0))
        raw = self.rfile.read(n_bytes)
        try:
            req = json.loads(raw or b'{}')
        except Exception:
            req = {'_unparseable': raw.decode('utf-8', 'replace')}
        n = next_count()
        log({'direction': 'POST', 'path': self.path, 'request_number': n, 'request': req})
        if not self.path.startswith('/v1/chat/completions'):
            self._json(404, {'error': {'message': 'not found', 'type': 'invalid_request_error'}})
            return
        resp = completion(req, n)
        if req.get('stream'):
            self.send_response(200)
            self.send_header('Content-Type', 'text/event-stream')
            self.end_headers()
            choice = resp['choices'][0]
            msg = choice['message']
            chunk = {'id': resp['id'], 'object': 'chat.completion.chunk', 'created': resp['created'],
                     'model': resp['model'],
                     'choices': [{'index': 0, 'delta': {'role': 'assistant'}, 'finish_reason': None}]}
            self.wfile.write(('data: ' + json.dumps(chunk) + '\n\n').encode())
            if msg.get('tool_calls'):
                for i, tc in enumerate(msg['tool_calls']):
                    chunk = {'id': resp['id'], 'object': 'chat.completion.chunk', 'created': resp['created'],
                             'model': resp['model'],
                             'choices': [{'index': 0, 'delta': {'tool_calls': [{
                                 'index': i, 'id': tc['id'], 'type': 'function',
                                 'function': tc['function']}]}, 'finish_reason': None}]}
                    self.wfile.write(('data: ' + json.dumps(chunk) + '\n\n').encode())
            elif msg.get('content'):
                chunk = {'id': resp['id'], 'object': 'chat.completion.chunk', 'created': resp['created'],
                         'model': resp['model'],
                         'choices': [{'index': 0, 'delta': {'content': msg['content']}, 'finish_reason': None}]}
                self.wfile.write(('data: ' + json.dumps(chunk) + '\n\n').encode())
            chunk = {'id': resp['id'], 'object': 'chat.completion.chunk', 'created': resp['created'],
                     'model': resp['model'],
                     'choices': [{'index': 0, 'delta': {}, 'finish_reason': choice['finish_reason']}]}
            self.wfile.write(('data: ' + json.dumps(chunk) + '\n\n').encode())
            usage_chunk = {'id': resp['id'], 'object': 'chat.completion.chunk', 'created': resp['created'],
                           'model': resp['model'], 'choices': [], 'usage': resp['usage']}
            if scenario() != 'nousage':
                self.wfile.write(('data: ' + json.dumps(usage_chunk) + '\n\n').encode())
            self.wfile.write(b'data: [DONE]\n\n')
            self.wfile.flush()
        else:
            self._json(200, resp)


if __name__ == '__main__':
    HTTPServer(('127.0.0.1', 8899), H).serve_forever()
