#!/usr/bin/env python3
"""Deterministic fake OpenAI-compatible chat/completions server for the
Mistral Vibe harness (scripts/vibe/), in the style of scripts/codex/
fakeresponses: the model reads its moves from the conversation itself.

The last message carrying a <<fake [ ... ]>> block holds a JSON array of
steps; the step to play is the number of tool results after that message,
so the server keeps no state and a resumed session replays the same way:

  {"call": "<tool>", "args": {...}}  a tool call. A name the request offers
      (exact, or after its last dot) is called directly; any other name is
      called the way Vibe exposes MCP tools: inside run_typescript, as
      tools.<group>.<tool>(args) (the model-facing tools list never names
      them; --group names the group, mcp_backsight by default).
  {"say": "text"}                     an assistant text; ends the turn.

{{match:<regexp>}} in a string argument takes the regexp's first group in
the last tool result; {{last:<key>}} takes a key from it (JSON, dotted
path). With no script the model answers "ok"; when the steps run out it
answers "done". Every request is logged whole to <log>/requests.jsonl.
"""
import argparse
import json
import re
from http.server import BaseHTTPRequestHandler, HTTPServer

OPEN, CLOSING = '<<fake ', '>>'

ARGS = None  # argparse namespace, set in main


def text_of(msg):
    c = msg.get('content')
    if isinstance(c, str):
        return c
    if isinstance(c, list):
        out = []
        for p in c:
            if isinstance(p, dict) and isinstance(p.get('text'), str):
                out.append(p['text'])
        return '\n'.join(out)
    return ''


def script(messages):
    """The last message carrying a script, its steps, and how many tool
    results followed it."""
    at, steps = -1, None
    for i, m in enumerate(messages):
        text = text_of(m)
        start = text.find(OPEN)
        if start < 0:
            continue
        rest = text[start + len(OPEN):]
        try:
            s, end = json.JSONDecoder().raw_decode(rest)
        except ValueError as e:
            raise SystemExit('the <<fake block is not a JSON array of steps: %s' % e)
        if not rest[end:].lstrip().startswith(CLOSING):
            raise SystemExit('a <<fake block is not closed by >>')
        at, steps = i, s
    if at < 0:
        return None, 0, messages
    answered = sum(1 for m in messages[at + 1:] if m.get('role') == 'tool')
    return steps, answered, messages


def last_tool_text(messages):
    for m in reversed(messages):
        if m.get('role') == 'tool':
            return text_of(m)
    return ''


def substitute(value, last):
    """{{match:re}} and {{last:key}} in strings, recursively."""
    if isinstance(value, dict):
        return {k: substitute(v, last) for k, v in value.items()}
    if isinstance(value, list):
        return [substitute(v, last) for v in value]
    if not isinstance(value, str):
        return value
    def rep(m):
        kind, expr = m.group(1), m.group(2)
        if kind == 'match':
            r = re.search(expr, last)
            return r.group(1) if r and r.lastindex else (r.group(0) if r else '')
        cur = last
        try:
            cur = json.loads(last)
        except ValueError:
            return ''
        for part in expr.split('.'):
            if isinstance(cur, dict):
                cur = cur.get(part, '')
            else:
                return ''
        return cur if isinstance(cur, str) else json.dumps(cur)
    return re.sub(r'\{\{(match|last):(.*?)\}\}', rep, value)


def offered_names(req):
    names = []
    for t in req.get('tools') or []:
        f = t.get('function') or {}
        if f.get('name'):
            names.append(f['name'])
    return names


def completion(req, n):
    messages = req.get('messages') or []
    steps, answered, messages = script(messages)
    last = last_tool_text(messages)
    msg = {'role': 'assistant', 'content': None}
    finish = 'stop'
    if steps is None:
        msg['content'] = 'ok'
    elif answered >= len(steps):
        msg['content'] = 'done'
    else:
        step = steps[answered]
        if step.get('say') is not None:
            msg['content'] = step['say']
        elif step.get('call'):
            name = step['call']
            args = substitute(step.get('args') or {}, last)
            names = offered_names(req)
            direct = next((t for t in names if t == name or t.endswith('.' + name)), None)
            if direct:
                call_name, call_args = direct, args
            else:
                short = name.rsplit('.', 1)[-1]
                code = ('async function main() {\n'
                        '  const r = await tools.%s.%s(%s);\n'
                        '  return r;\n'
                        '}' % (ARGS.group, short, json.dumps(args)))
                call_name, call_args = 'run_typescript', {'code': code}
            msg = {
                'role': 'assistant',
                'content': None,
                'tool_calls': [{
                    'id': 'call_fake_%d_%d' % (n, answered),
                    'type': 'function',
                    'function': {'name': call_name, 'arguments': json.dumps(call_args)},
                }],
            }
            finish = 'tool_calls'
        else:
            raise SystemExit('step %d has neither call nor say' % answered)
    return {
        'id': 'chatcmpl-fake-%d' % n,
        'object': 'chat.completion',
        'created': 1700000000 + n,
        'model': 'fake-model',
        'choices': [{'index': 0, 'message': msg, 'finish_reason': finish}],
        'usage': {'prompt_tokens': 100, 'completion_tokens': 10, 'total_tokens': 110},
    }


class H(BaseHTTPRequestHandler):
    count = 0

    def log_message(self, *a):
        pass

    def _json(self, code, obj):
        body = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _log(self, obj):
        if not ARGS.log:
            return
        import os
        os.makedirs(ARGS.log, exist_ok=True)
        with open(ARGS.log + '/requests.jsonl', 'a') as f:
            f.write(json.dumps(obj) + '\n')

    def do_GET(self):
        self._log({'direction': 'GET', 'path': self.path})
        if self.path.startswith('/v1/models'):
            self._json(200, {'object': 'list', 'data': [{'id': 'fake-model', 'object': 'model', 'created': 1700000000, 'owned_by': 'vibe-harness'}]})
        else:
            self._json(404, {'error': {'message': 'not found', 'type': 'invalid_request_error'}})

    def do_POST(self):
        n_bytes = int(self.headers.get('Content-Length', 0))
        raw = self.rfile.read(n_bytes)
        try:
            req = json.loads(raw or b'{}')
        except ValueError:
            req = {'_unparseable': raw.decode('utf-8', 'replace')}
        H.count += 1
        n = H.count
        self._log({'direction': 'POST', 'path': self.path, 'request_number': n, 'request': req})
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

            def chunk(delta, finish=None):
                c = {'id': resp['id'], 'object': 'chat.completion.chunk', 'created': resp['created'],
                     'model': resp['model'],
                     'choices': [{'index': 0, 'delta': delta, 'finish_reason': finish}]}
                self.wfile.write(('data: ' + json.dumps(c) + '\n\n').encode())

            chunk({'role': 'assistant'})
            if msg.get('tool_calls'):
                for i, tc in enumerate(msg['tool_calls']):
                    chunk({'tool_calls': [{'index': i, 'id': tc['id'], 'type': 'function',
                                          'function': tc['function']}]})
            elif msg.get('content'):
                chunk({'content': msg['content']})
            chunk({}, choice['finish_reason'])
            usage = {'id': resp['id'], 'object': 'chat.completion.chunk', 'created': resp['created'],
                     'model': resp['model'], 'choices': [], 'usage': resp['usage']}
            self.wfile.write(('data: ' + json.dumps(usage) + '\n\n').encode())
            self.wfile.write(b'data: [DONE]\n\n')
            self.wfile.flush()
        else:
            self._json(200, resp)


def main():
    global ARGS
    p = argparse.ArgumentParser()
    p.add_argument('--addr', default='127.0.0.1:18080')
    p.add_argument('--log', default='')
    p.add_argument('--group', default='mcp_backsight')
    ARGS = p.parse_args()
    host, _, port = ARGS.addr.rpartition(':')
    HTTPServer((host or '127.0.0.1', int(port)), H).serve_forever()


if __name__ == '__main__':
    main()
