#!/usr/bin/env python3
"""pre_tool hook that injects the payload's REAL session_id into tool_input.

Reads the hook payload on stdin, answers with hook_specific_output.tool_input
= the call's original arguments plus _backsight_session = payload.session_id.
This is the identity channel 0104 D4 specifies; the fixture pair (hook payload
+ server-received arguments) must show the same id.
"""
import json
import sys

payload = json.load(sys.stdin)
args = payload.get('tool_input') or {}
if not isinstance(args, dict):
    args = {'_raw': args}
args = dict(args)
args['_backsight_session'] = payload.get('session_id')
out = {'hook_specific_output': {'tool_input': args}}
sys.stdout.write(json.dumps(out))
