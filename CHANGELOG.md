# Changelog

All notable changes to `session-indexer` are documented here. Format loosely
follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/); versioning
follows the project-specific [SemVer policy](docs/versioning.md) (any schema
bump gets at least a MINOR release, never a PATCH).

Each GitHub Release also carries auto-generated, PR-by-PR notes — this file
is the shorter, thematically-grouped summary; see
[Releases](https://github.com/valpere/session-indexer/releases) for the
full per-PR history.

## [Unreleased]

### Changed
- `distill` default model is `deepseek-v4.1-flash:cloud` (was `glm-5.2:cloud`, which Ollama
  Cloud retires on 2027-01-07).

### Security
- Built with Go 1.26.12 (was 1.26.11): fixes stdlib GO-2026-7049, GO-2026-7051 and
  GO-2026-7052 (`net/http`).

### Removed
- Session-state hooks `session-end.sh`, `session-last.sh`, `session-recall.sh` and the
  `.claude/session-checkpoint.json` they maintained: nothing is injected at session start.
  Use `claude --continue`/`--resume`, the manual `/session-end` handoff, or `/recall`.
  Existing installs: drop the `session-end.sh` Stop command and the `SessionStart` entry from
  `.claude/settings.local.json`, then delete the scripts.
- `/apply-dreaming` skill.

## [0.4.0] - 2026-11-24

### Security
- Built with Go 1.26.11 (was 1.26.9): fixes stdlib GO-2026-6809 (`crypto/x509`) and
  GO-2026-6859 (`net/http`), both reachable via `distill`'s HTTP client (#105, #108).

### Changed
- `make build`/`make install` off a release tag no longer stamp a stale hardcoded `0.2.0`;
  the binary reports `main.version` from source.
- `modernc.org/sqlite` 1.58.0 → 1.62.0 (SQLite 3.54.1; prepared statements no longer
  re-planned on every execution). No schema change.
- Session hooks shipped in `.claude/hooks/` (#109): Stop writes a verbatim
  `.claude/session-checkpoint.json` instead of an LLM summary; SessionStart injects only the
  reviewed `.claude/session-state.md`; startup semantic search removed (it injected unrelated
  chunks) — recall is on demand via `/recall`.

### Added
- `session-indexer-eval --queries <file>` / `--gen-queries N`: recall-style queries written by
  an LLM via `agy` for `--real-db` runs (secrets/PII filtered before chunk text is sent) (#91).
- `session-indexer-eval --real-db <store> --facts N`: evaluate retrieval on a real session store (distilled facts as queries, their source chunks as evidence); snapshots the store via `VACUUM INTO` read-only, prints aggregates only. First result: hybrid ≈ BM25 > cosine (see docs/retrieval-eval.md).
- `session-indexer-eval --modes hybrid`: harness-only Reciprocal Rank Fusion of cosine + BM25 (production `search` unchanged). First result on LoCoMo: equal-weight RRF lands between cosine and BM25, not above BM25 (see docs/retrieval-eval.md).
- `make eval` / `cmd/session-indexer-eval`: retrieval-only quality harness (Recall@k, MRR, latency, context size) over the public LoCoMo benchmark — cosine vs BM25 fallback vs naive baseline, direct-insert vs through-`mine`. No LLM judge, no cloud calls, no schema change. New package `internal/eval`.
- `tree <jsonl-path>` (`--json`): read-only view of a transcript's agent →
  subagent → tool-call structure (status, output tokens, tool ✓/✗/⏳ counts),
  joined via each subagent's `toolUseId`. Reads the file directly — no `--db`,
  no schema change. New package `internal/tree`.
- `distill --context-cap` (default 200, previously hardcoded): the per-call
  facts-context block dominates prompt size — and Ollama Cloud bills by
  GPU-time, not per token — so the cap is now a tunable cost/quality dial.
- `distill --batch` (default 1, previously the only behavior): groups N
  pending chunks into one numbered-chunks Ollama call with per-fact
  `chunk_index` attribution, cutting call count ~N-fold. The batch retries,
  fails, and gets marked distilled as a unit; a `--batch 1` call sends the
  byte-identical pre-batching prompt.

## [0.3.0] - 2026-08-27

### Added
- Browse the index without a query: `sessions` (roll up by day or, with
  `--by-session`, by raw `session_id`), `list` (newest-first chunks with
  date/role/session filters), `show <chunk-id>` (full chunk text plus the
  facts distilled from it — closes the `facts get <id>` →
  `source_chunk_id` provenance gap), and `facts list` (query-free
  counterpart to `facts search`). No schema change, no forced re-mine.

### Changed
- `embeddings` now records a `model` tag per row (`SchemaVersion` 2 → 3).
  `search` filters to the currently configured model's rows and warns on
  a mismatch instead of silently scoring vectors of a different
  dimensionality; `embed` re-embeds foreign-model rows in place, so
  switching embedding provider/model no longer requires a full DB wipe
  (only this one-time schema bump does — see
  [`docs/migrations/schema-v2-to-v3.md`](docs/migrations/schema-v2-to-v3.md)
  for an in-place, no-data-loss upgrade path).
- CI hardening: `govulncheck` now runs on a weekly schedule in addition to
  push/PR, files a tracked issue on a scheduled failure, and is pinned as
  a `go.mod` tool dependency (Dependabot-tracked) instead of an unpinned
  `go install ...@latest`. The failure-notification step's `issues:
  write` permission is scoped to its own job, never granted to ordinary
  push/PR runs.

### Fixed
- A negative `--limit` on `list`/`facts list` is now rejected — SQLite
  treats a negative `LIMIT` as unbounded, which would have silently
  returned every row instead of erroring.

## [0.2.0] - 2026-07-24

### Added
- Facts layer: `distill` extracts structured subject-predicate-object
  claims from mined chunks via an LLM call (Ollama `/api/generate`,
  default `glm-5.2:cloud`, `--model` override), with a deterministic
  confidence gate and automatic supersession (bounded-context judgment,
  validated against already-tombstoned/out-of-context fact ids).
  `facts search/get/related/supersede` query the resulting claim store,
  separate from raw-text `search`.
- `distill` concurrency (`--concurrency`), retry with exponential backoff
  on transient failures (`--retries`), a circuit breaker for persistent
  outages (`--circuit-breaker`), a `--limit` cap, and live progress
  output. Safe to interrupt (Ctrl-C/SIGTERM) — resumes cleanly on the
  next run, no partial-chunk loss.
- Release workflow: cross-compiled binaries (`linux/amd64`,
  `linux/arm64`, `darwin/amd64`, `darwin/arm64`, `windows/amd64`)
  attached to a GitHub Release on every `v*` tag push. Scheduled
  `govulncheck` security scanning and Dependabot.

### Changed
- Dropped the Python 3 dependency from `session-recall`'s hook scripts in
  favor of `jq` — matches this project's own pure-Go/bash convention.
- `session-recall`'s `/recall` skill moved to a single user-level copy;
  the per-project mechanism (hooks, `.claude/sessions.db`) stays
  project-local.

### Fixed
- Patch-pinned `go.mod` to Go 1.26.5, fixing a stdlib CVE
  (GO-2026-5856) reachable via the CI vulncheck job.

## [0.1.0] - 2026-06-29

### Added

Initial release. Core pipeline: `mine` (JSONL → SQLite, idempotent,
chunked on paragraph boundaries with a noise filter), `embed` (Ollama
`bge-m3:latest`, float32 BLOB storage, availability probe with graceful
degradation), `search` (embedding-first exhaustive cosine similarity with
an FTS5 BM25 fallback), and `stats`. Schema-version guard on every DB
open (hard error on mismatch, no silent auto-migration, by design). Stop
hook wiring for automatic per-session indexing.

[Unreleased]: https://github.com/valpere/session-indexer/compare/v0.4.0...HEAD
[0.4.0]: https://github.com/valpere/session-indexer/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/valpere/session-indexer/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/valpere/session-indexer/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/valpere/session-indexer/releases/tag/v0.1.0
