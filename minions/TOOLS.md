# Minions

Agent-only helpers. Nothing (hooks, CI, Makefile, services) may depend on them.

- `minions/pr-wait-merge.sh <PR>` — wait for CI, squash-merge on green, fast-forward `main`. Only after review. Test: `minions/pr-wait-merge_test.sh`.
