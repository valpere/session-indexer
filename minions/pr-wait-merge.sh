#!/usr/bin/env bash
# usage: minions/pr-wait-merge.sh <PR>
# Wait for CI; if green, squash-merge (--delete-branch) and fast-forward main.
# Run only after the PR has been reviewed.
set -uo pipefail
PR="${1:?usage: pr-wait-merge.sh <PR>}"
SLEEP="${PR_WAIT_SLEEP:-20}"

head=$(gh pr view "$PR" --json headRefOid --jq .headRefOid) || exit 1
for _ in $(seq 1 45); do
  checks=$(gh pr checks "$PR" 2>&1)
  states=$(cut -s -f2 <<<"$checks")
  # no states yet: checks are not registered right after a push
  [ -n "$states" ] && ! grep -qx pending <<<"$states" && break
  sleep "$SLEEP"
done
if [ -n "$states" ]; then cut -s -f1,2 <<<"$checks"; else echo "$checks"; fi

if ! grep -qx pass <<<"$states" || grep -qvxE 'pass|skipping' <<<"$states"; then
  echo "NOT merged: CI is not green."; exit 1
fi
gh pr merge "$PR" --squash --delete-branch --match-head-commit "$head" || { echo "NOT merged: gh pr merge failed."; exit 1; }
git switch -q main && git pull -q --ff-only && git log --oneline -1 \
  || { echo "PR merged, but syncing local main failed."; exit 1; }
