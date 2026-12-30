# Minions

Agent-only helpers. Nothing (hooks, CI, Makefile, services) may depend on them.

- `minions/pr-wait-merge.sh <PR>` — wait for CI, squash-merge on green, fast-forward `main`. Only after review. Test: `minions/pr-wait-merge_test.sh`.
- `minions/review-fanout.sh <PR>` — `/fix-review` Steps 0-3: three Ollama reviewers in parallel, prints findings, appends round telemetry. Arbitration stays with the agent.
- `minions/review-verdict.sh <PR> [confirmed] [dismissed] [added] [escalated]` — append the arbiter telemetry row after `review-fanout.sh`; counts default to 0. Test: `minions/review-verdict_test.sh`.
