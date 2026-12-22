#!/bin/sh
# A stand-in for `opencode run --format json`: one event a line.
# OPENCODE_TEST_MODE: "" answers after one tool call, "error" fails, "limit" is refused for rate reasons.
capture="${OPENCODE_TEST_CAPTURE:-/dev/null}"
printf '%s\n' "$*" > "$capture.args"
cat > "$capture.stdin"
case "$OPENCODE_TEST_MODE" in
error) echo '{"type":"error","timestamp":1,"sessionID":"ses_1","error":{"type":"provider.no-route","message":"Model unavailable: nosuch/model"}}'; exit 0;;
limit) echo '{"type":"error","timestamp":1,"sessionID":"ses_1","error":{"type":"provider.error","message":"429 Too Many Requests: rate limit exceeded"}}'; exit 0;;
esac
cat <<'JSON'
{"type":"step_start","timestamp":1797976656684,"sessionID":"ses_1","part":{"messageID":"msg_1","type":"step-start"}}
{"type":"text","timestamp":1797976656900,"sessionID":"ses_1","part":{"messageID":"msg_1","type":"text","text":"Let me check."}}
{"type":"tool_use","timestamp":1797976657532,"sessionID":"ses_1","part":{"id":"call_1","messageID":"msg_1","type":"tool","tool":"shell","state":{"status":"completed","input":{"command":"echo tool-check"},"output":"tool-check\n","time":{"start":1797976657130,"end":1797976657532}}}}
{"type":"step_finish","timestamp":1797976657534,"sessionID":"ses_1","part":{"messageID":"msg_1","type":"step-finish","reason":"tool-calls","cost":0.001,"tokens":{"input":100,"output":10,"reasoning":5,"cache":{"read":512,"write":3}}}}
{"type":"step_start","timestamp":1797976659056,"sessionID":"ses_1","part":{"messageID":"msg_2","type":"step-start"}}
{"type":"text","timestamp":1797976659900,"sessionID":"ses_1","part":{"messageID":"msg_2","type":"text","text":"the answer"}}
{"type":"step_finish","timestamp":1797976659904,"sessionID":"ses_1","part":{"messageID":"msg_2","type":"step-finish","reason":"stop","cost":0.002,"tokens":{"input":20,"output":5,"reasoning":1,"cache":{"read":1000,"write":0}}}}
JSON
