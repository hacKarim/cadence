#!/bin/sh
# A stand-in for the claude CLI being refused by a usage limit. It emits the
# message list --output-format json --verbose produces, with the reset in the
# rate_limit_event. CLAUDE_TEST_RESET is the reset as Unix seconds.
capture="${CLAUDE_TEST_CAPTURE:-/dev/null}"
printf '%s\n' "$*" > "$capture.args"
cat > "$capture.stdin"
cat <<JSON
[{"type":"system","subtype":"init","session_id":"sess-123","tools":["Bash"]},
 {"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":${CLAUDE_TEST_RESET:-1798149600},"rateLimitType":"five_hour","isUsingOverage":false,"unifiedWindows":{"five_hour":{"utilization":1,"resetsAt":${CLAUDE_TEST_RESET:-1798149600},"status":"rejected"}}},"session_id":"sess-123"},
 {"type":"result","subtype":"success","is_error":true,"result":"You've hit your session limit · resets 4:20am (Europe/Warsaw)","session_id":"sess-123","total_cost_usd":0,"usage":{"input_tokens":0,"output_tokens":0}}]
JSON
exit 1
