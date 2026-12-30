#!/usr/bin/env bash
# Tests for review-verdict.sh: run in a temp dir, check the appended row.
script=$(cd "$(dirname "$0")" && pwd)/review-verdict.sh
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT
mkdir -p "$T/.claude/skills/fix-review"; cd "$T" || exit 1
log=.claude/skills/fix-review/telemetry.jsonl
fail=0
check() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fail=1; fi; }
row() { tail -1 $log | jq -c '[.pr_number,.round_number,.confirmed,.dismissed,.added_new,.escalated]'; }

bash "$script" 7
check "counts default to zero" '[[ $(row) == "[7,\"arbiter\",0,0,0,0]" ]]'
bash "$script" 8 2 3 1 4
check "counts are recorded" '[[ $(row) == "[8,\"arbiter\",2,3,1,4]" ]]'
check "rows are appended" '[[ $(wc -l <$log) == 2 ]]'
check "missing PR fails" '! bash "$script" 2>/dev/null'
check "non-number fails without writing" '! bash "$script" 9 x 2>/dev/null && [[ $(wc -l <$log) == 2 ]]'
exit $fail
