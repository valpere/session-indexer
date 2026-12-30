#!/usr/bin/env bash
# usage: minions/review-verdict.sh <PR> [confirmed] [dismissed] [added] [escalated]
# Appends the /fix-review arbiter telemetry row; counts default to 0.
set -euo pipefail
PR="${1:?usage: review-verdict.sh <PR> [confirmed] [dismissed] [added] [escalated]}"
jq -cn --argjson pr "$PR" --argjson c "${2:-0}" --argjson d "${3:-0}" \
  --argjson a "${4:-0}" --argjson e "${5:-0}" \
  '{timestamp:(now|todate),pr_number:$pr,round_number:"arbiter",model:"claude",provider:"local",confirmed:$c,escalated:$e,dismissed:$d,added_new:$a,parallel:true}' \
  >>.claude/skills/fix-review/telemetry.jsonl
