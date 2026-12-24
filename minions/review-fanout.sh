#!/usr/bin/env bash
# usage: minions/review-fanout.sh <PR>
# /fix-review Steps 0-3 (Ollama Cloud): three reviewers in parallel, findings
# and round telemetry. Arbitration stays with the agent. No external failover.
set -euo pipefail
PR="${1:?usage: review-fanout.sh <PR>}"
SKILL=.claude/skills/fix-review
CFG=$SKILL/config.yaml
source .claude/skills/lib/env.sh
source .claude/skills/lib/rest.sh
load_env_key OLLAMA_API_KEY
url=$(grep '^ollama_api_url:' $CFG | awk '{print $2}')

diff=$(gh pr diff "$PR")
docs=$SKILL/docs-prompt.txt
[[ -f $docs ]] || docs=$HOME/.claude/skills/fix-review/docs-prompt.txt
if gh pr diff "$PR" --name-only | grep -qvE '\.(md|ya?ml|toml)$|^docs/|^\.gitignore$' || [[ ! -f $docs ]]; then
  tpl=$(awk '/^\*\*Prompt template\*\*/{f=1;next} f&&/^```$/{if(body)exit; body=1;next} body' $SKILL/SKILL.md)
else
  tpl=$(cat "$docs")
fi
[[ $tpl == *'{DIFF}'* && -n $diff ]] || { echo "no prompt template or empty diff" >&2; exit 1; }
context=$(head -150 CLAUDE.md)
prompt=${tpl//\{PROJECT_CONTEXT\}/"$context"}
prompt=${prompt//\{DIFF\}/"$diff"}
system="You are a senior code reviewer. Respond with a raw JSON array only. No issues: []. At most 8 findings, most severe first; each body under 30 words; only real issues."

dir=$(mktemp -d -t fix-review-XXXX)
round() {
  local n=$1 model think payload start
  model=$(yq -r ".reviewers.ollama_cloud.round_$n.model" $CFG)
  think=$(yq -r ".reviewers.ollama_cloud.round_$n.think // true" $CFG)
  payload=$(jq -n --arg m "$model" --arg s "$system" --arg u "$prompt" --argjson t "$think" \
    '{model:$m,messages:[{role:"system",content:$s},{role:"user",content:$u}],stream:false,think:$t}')
  start=$(date +%s%3N)
  rest_post "$url" "$payload" "$OLLAMA_API_KEY" >"$dir/round_$n.raw.json" || true
  echo "$model $(($(date +%s%3N) - start))" >"$dir/round_$n.meta"
}
for n in 1 2 3; do round $n & done
wait

for n in 1 2 3; do
  read -r model ms <"$dir/round_$n.meta"
  raw=$dir/round_$n.raw.json
  content=$(jq -r '.message.content // empty' "$raw" 2>/dev/null | sed -E 's/^```(json)?//; s/```$//') || content=
  ok=true count=0
  if jq -e 'type=="array"' <<<"$content" >/dev/null 2>&1; then
    count=$(jq length <<<"$content")
    echo "== round $n $model (${ms} ms): $count"; jq -c '.[]' <<<"$content"
  else
    ok=false
    echo "== round $n $model (${ms} ms): NOT a JSON array, read $raw"
  fi
  jq -cn --argjson pr "$PR" --argjson n "$n" --arg m "$model" --argjson c "$count" \
    --argjson ok $ok --argjson ms "$ms" \
    '{timestamp:(now|todate),pr_number:$pr,round_number:$n,model:$m,provider:"ollama",findings_count:$c,parse_ok:$ok,duration_ms:$ms,parallel:true}' \
    >>$SKILL/telemetry.jsonl
done
