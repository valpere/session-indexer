package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/valpere/session-indexer/internal"
	"github.com/valpere/session-indexer/internal/browse"
	"github.com/valpere/session-indexer/internal/db"
	"github.com/valpere/session-indexer/internal/distill"
	"github.com/valpere/session-indexer/internal/embed"
	"github.com/valpere/session-indexer/internal/facts"
	"github.com/valpere/session-indexer/internal/mine"
	"github.com/valpere/session-indexer/internal/search"
	"github.com/valpere/session-indexer/internal/tree"
)

// version is the current release; overridden at build time via
// -ldflags "-X main.version=x.y.z" (see Makefile).
var version = "0.4.0"

func main() {
	var dbPath string

	root := &cobra.Command{
		Use:           "session-indexer",
		Short:         "Index and semantically search Claude Code sessions",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVar(&dbPath, "db", "", "path to sessions.db (required)")

	mineCmd := &cobra.Command{
		Use:   "mine <jsonl-path>",
		Short: "Parse a JSONL session and index it",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if dbPath == "" {
				return fmt.Errorf("--db is required")
			}
			emb := embed.NewClient()
			// 50s deadline leaves headroom under the 60s Stop-hook budget;
			// chunks past the deadline are stored but deferred to `embed`.
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
			defer cancel()
			res, err := mine.Run(ctx, dbPath, args[0], emb)
			if err != nil {
				return err
			}
			// No embeddings at all and nothing deferred: either Ollama was
			// unavailable or every Embed call failed. Don't claim a cause we
			// can't confirm — just point at the backfill command.
			if res.Embedded == 0 && res.ChunksInserted > 0 && res.Deferred == 0 {
				fmt.Fprintf(os.Stderr, "warn: indexed without embeddings — run: session-indexer embed --db %s\n", dbPath)
			}
			if res.Deferred > 0 {
				fmt.Fprintf(os.Stderr, "warn: %d chunks deferred (run: session-indexer embed --db %s)\n",
					res.Deferred, dbPath)
			}
			fmt.Printf("mined: %d chunks inserted, %d embedded, %d skipped, %d deferred\n",
				res.ChunksInserted, res.Embedded, res.Skipped, res.Deferred)
			return nil
		},
	}

	var limit int
	var asJSON bool
	searchCmd := &cobra.Command{
		Use:   "search <query>",
		Short: "Semantic search over indexed sessions",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if dbPath == "" {
				return fmt.Errorf("--db is required")
			}
			d, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer d.Close()
			emb := embed.NewClient()
			res, used, err := search.Search(d, emb, args[0], limit)
			if err != nil {
				return err
			}
			// Warn when cosine was used but some chunks lack embeddings:
			// those chunks are invisible to search until `embed` backfills them.
			if used {
				if st, e := search.GetStats(d, dbPath); e == nil && st.Pending > 0 {
					fmt.Fprintf(os.Stderr,
						"warn: %d chunks not yet embedded — results may be incomplete; run: session-indexer embed --db %s\n",
						st.Pending, dbPath)
				}
				// Warn when rows exist under a different model tag than the
				// one currently configured — cosineSearch filters those out
				// entirely rather than silently mis-scoring them, so they're
				// invisible to search until `embed` re-embeds them.
				if models, e := db.EmbeddingModels(d); e == nil {
					current := embed.ModelTag(emb)
					var otherCount int
					for _, mc := range models {
						if mc.Model != current {
							otherCount += mc.Count
						}
					}
					if otherCount > 0 {
						fmt.Fprintf(os.Stderr,
							"warn: %d chunks embedded with a different model (current: %s) — excluded from results; run: session-indexer embed --db %s\n",
							otherCount, current, dbPath)
					}
				}
			}
			return printResults(res, used, asJSON)
		},
	}
	searchCmd.Flags().IntVar(&limit, "limit", 5, "max results")
	searchCmd.Flags().BoolVar(&asJSON, "json", false, "machine-readable output")

	embedCmd := &cobra.Command{
		Use:   "embed",
		Short: "Backfill embeddings for chunks missing them",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if dbPath == "" {
				return fmt.Errorf("--db is required")
			}
			return runEmbed(dbPath)
		},
	}

	statsCmd := &cobra.Command{
		Use:   "stats",
		Short: "Report index state",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if dbPath == "" {
				return fmt.Errorf("--db is required")
			}
			d, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer d.Close()
			st, err := search.GetStats(d, dbPath)
			if err != nil {
				return err
			}
			fmt.Printf("Sessions indexed: %d\nChunks total:     %d\nWith embeddings:  %d (%d pending)\nFacts current:    %d\nPending distill:  %d\nOldest entry:     %s\nNewest entry:     %s\nDB size:          %s\n",
				st.Sessions, st.Chunks, st.Embedded, st.Pending, st.Facts, st.PendingDistill, st.Oldest, st.Newest, st.DBSize)
			for _, mc := range st.EmbeddingModels {
				fmt.Printf("  embedding model: %-30s %d chunks\n", mc.Model, mc.Count)
			}
			return nil
		},
	}

	var listLimit int
	var listSince, listUntil, listRole, listSession string
	var listJSON bool
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "List chunks without a query, newest first",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if dbPath == "" {
				return fmt.Errorf("--db is required")
			}
			d, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer d.Close()
			res, err := browse.ListChunks(d, browse.ListOpts{
				Limit: listLimit, Since: listSince, Until: listUntil,
				Role: listRole, Session: listSession,
			})
			if err != nil {
				return err
			}
			return printChunks(res, listJSON)
		},
	}
	listCmd.Flags().IntVar(&listLimit, "limit", 20, "max chunks")
	listCmd.Flags().StringVar(&listSince, "since", "", "only chunks on/after this date (YYYY-MM-DD)")
	listCmd.Flags().StringVar(&listUntil, "until", "", "only chunks on/before this date (YYYY-MM-DD)")
	listCmd.Flags().StringVar(&listRole, "role", "", "filter by role: user or assistant")
	listCmd.Flags().StringVar(&listSession, "session", "", "filter by exact session_id")
	listCmd.Flags().BoolVar(&listJSON, "json", false, "machine-readable output")

	var showJSON bool
	showCmd := &cobra.Command{
		Use:   "show <chunk-id>",
		Short: "Show one chunk's full content and the facts distilled from it",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if dbPath == "" {
				return fmt.Errorf("--db is required")
			}
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("invalid chunk id %q: %w", args[0], err)
			}
			d, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer d.Close()
			chunk, err := browse.GetChunk(d, id)
			if err != nil {
				return err
			}
			chunkFacts, err := facts.BySourceChunk(d, id)
			if err != nil {
				return err
			}
			return printChunkDetail(chunk, chunkFacts, showJSON)
		},
	}
	showCmd.Flags().BoolVar(&showJSON, "json", false, "machine-readable output")

	var treeJSON bool
	treeCmd := &cobra.Command{
		Use:   "tree <jsonl-path>",
		Short: "Print a transcript's agent/subagent/tool-call tree (reads the file; no --db)",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			s, err := tree.Build(args[0])
			if err != nil {
				return err
			}
			if treeJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(s)
			}
			tree.Render(os.Stdout, s)
			return nil
		},
	}
	treeCmd.Flags().BoolVar(&treeJSON, "json", false, "machine-readable output")

	var bySession bool
	var sessionsJSON bool
	sessionsCmd := &cobra.Command{
		Use:   "sessions",
		Short: "Roll up indexed chunks by day (or by session_id with --by-session)",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if dbPath == "" {
				return fmt.Errorf("--db is required")
			}
			d, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer d.Close()
			if bySession {
				res, err := browse.Sessions(d)
				if err != nil {
					return err
				}
				return printSessions(res, sessionsJSON)
			}
			res, err := browse.Days(d)
			if err != nil {
				return err
			}
			return printDays(res, sessionsJSON)
		},
	}
	sessionsCmd.Flags().BoolVar(&bySession, "by-session", false, "group by raw session_id instead of day (skewed — see README)")
	sessionsCmd.Flags().BoolVar(&sessionsJSON, "json", false, "machine-readable output")

	var threshold float64
	var distillModel string
	var distillConcurrency int
	var distillLimit int
	var distillRetries int
	var distillCircuitBreaker int
	var distillContextCap int
	var distillBatch int
	distillCmd := &cobra.Command{
		Use:   "distill",
		Short: "Extract structured facts from mined chunks (LLM, Ollama)",
		Long: "Extract structured facts from mined chunks (LLM, Ollama).\n\n" +
			"Safe to interrupt (Ctrl-C / SIGTERM) or stop early: chunks are marked\n" +
			"distilled one at a time as they complete, so re-running the same\n" +
			"command later picks up exactly where this run left off — nothing to\n" +
			"resume manually.",
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if dbPath == "" {
				return fmt.Errorf("--db is required")
			}
			return runDistill(dbPath, threshold, distillModel, distillConcurrency, distillLimit, distillRetries, distillCircuitBreaker, distillContextCap, distillBatch)
		},
	}
	distillCmd.Flags().Float64Var(&threshold, "threshold", 0.7, "minimum confidence to store a fact")
	distillCmd.Flags().StringVar(&distillModel, "model", "", "Ollama chat/generate model (default: $OLLAMA_DISTILL_MODEL or deepseek-v4.1-flash:cloud)")
	distillCmd.Flags().IntVar(&distillConcurrency, "concurrency", 1, "chunks distilled in parallel (network-bound; DB writes stay serialized; Ollama cloud 429s above ~20)")
	distillCmd.Flags().IntVar(&distillLimit, "limit", 0, "max chunks to process this run (0 = all pending)")
	distillCmd.Flags().IntVar(&distillRetries, "retries", 2, "extra attempts for a chunk that errors (e.g. 429), with exponential backoff, before leaving it for the next run")
	distillCmd.Flags().IntVar(&distillCircuitBreaker, "circuit-breaker", 5, "stop the run after this many consecutive chunks fail all their retries (0 disables; signals a persistent outage, not a blip — e.g. Ollama quota exhausted)")
	distillCmd.Flags().IntVar(&distillContextCap, "context-cap", 200, "max current facts fed to the distiller for supersession judgment (the context block dominates per-call cost; smaller = cheaper calls)")
	distillCmd.Flags().IntVar(&distillBatch, "batch", 1, "pending chunks per Ollama call (Ollama cloud bills per call, so batching N chunks cuts call count ~N-fold; the batch retries and gets marked as a unit)")

	var factsLimit int
	var factsJSON bool
	var includeExpired bool
	factsSearchCmd := &cobra.Command{
		Use:   "search <query>",
		Short: "Keyword search over distilled facts",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if dbPath == "" {
				return fmt.Errorf("--db is required")
			}
			d, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer d.Close()
			res, err := facts.Search(d, args[0], factsLimit, includeExpired)
			if err != nil {
				return err
			}
			return printFacts(res, factsJSON)
		},
	}
	factsSearchCmd.Flags().IntVar(&factsLimit, "limit", 5, "max results")
	factsSearchCmd.Flags().BoolVar(&factsJSON, "json", false, "machine-readable output")
	factsSearchCmd.Flags().BoolVar(&includeExpired, "include-expired", false, "include tombstoned facts")

	var factsGetJSON bool
	factsGetCmd := &cobra.Command{
		Use:   "get <id>",
		Short: "Show a fact and its supersedes edges",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if dbPath == "" {
				return fmt.Errorf("--db is required")
			}
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("invalid fact id %q: %w", args[0], err)
			}
			d, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer d.Close()
			fact, incoming, outgoing, err := facts.Get(d, id)
			if err != nil {
				return err
			}
			return printFactDetail(fact, incoming, outgoing, factsGetJSON)
		},
	}
	factsGetCmd.Flags().BoolVar(&factsGetJSON, "json", false, "machine-readable output")

	var factsRelatedJSON bool
	factsRelatedCmd := &cobra.Command{
		Use:   "related <id>",
		Short: "List facts depth-1 related via supersedes",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if dbPath == "" {
				return fmt.Errorf("--db is required")
			}
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("invalid fact id %q: %w", args[0], err)
			}
			d, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer d.Close()
			res, err := facts.Related(d, id)
			if err != nil {
				return err
			}
			return printFacts(res, factsRelatedJSON)
		},
	}
	factsRelatedCmd.Flags().BoolVar(&factsRelatedJSON, "json", false, "machine-readable output")

	factsSupersedeCmd := &cobra.Command{
		Use:   "supersede <new-id> <old-id>",
		Short: "Manually tombstone old-id in favor of new-id (audit/override backstop)",
		Args:  cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			if dbPath == "" {
				return fmt.Errorf("--db is required")
			}
			newID, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("invalid new-id %q: %w", args[0], err)
			}
			oldID, err := strconv.ParseInt(args[1], 10, 64)
			if err != nil {
				return fmt.Errorf("invalid old-id %q: %w", args[1], err)
			}
			d, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer d.Close()
			changed, err := db.SupersedeFact(d, newID, oldID, time.Now().UTC().Format(time.RFC3339))
			if err != nil {
				return err
			}
			if !changed {
				fmt.Printf("fact %d was already tombstoned; no change made\n", oldID)
				return nil
			}
			fmt.Printf("fact %d superseded by %d\n", oldID, newID)
			return nil
		},
	}

	var factsListLimit int
	var factsListSince, factsListUntil string
	var factsListMinConfidence float64
	var factsListIncludeExpired bool
	var factsListJSON bool
	factsListCmd := &cobra.Command{
		Use:   "list",
		Short: "List facts without a query, newest first",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			if dbPath == "" {
				return fmt.Errorf("--db is required")
			}
			d, err := db.Open(dbPath)
			if err != nil {
				return err
			}
			defer d.Close()
			res, err := facts.List(d, facts.ListOpts{
				Limit: factsListLimit, Since: factsListSince, Until: factsListUntil,
				MinConfidence: factsListMinConfidence, IncludeExpired: factsListIncludeExpired,
			})
			if err != nil {
				return err
			}
			return printFacts(res, factsListJSON)
		},
	}
	factsListCmd.Flags().IntVar(&factsListLimit, "limit", 20, "max facts")
	factsListCmd.Flags().StringVar(&factsListSince, "since", "", "only facts on/after this date (YYYY-MM-DD)")
	factsListCmd.Flags().StringVar(&factsListUntil, "until", "", "only facts on/before this date (YYYY-MM-DD)")
	factsListCmd.Flags().Float64Var(&factsListMinConfidence, "min-confidence", 0, "only facts at/above this confidence")
	factsListCmd.Flags().BoolVar(&factsListIncludeExpired, "include-expired", false, "include tombstoned facts")
	factsListCmd.Flags().BoolVar(&factsListJSON, "json", false, "machine-readable output")

	factsCmd := &cobra.Command{Use: "facts", Short: "Query the distilled facts layer"}
	factsCmd.AddCommand(factsSearchCmd, factsListCmd, factsGetCmd, factsRelatedCmd, factsSupersedeCmd)

	root.AddCommand(mineCmd, searchCmd, embedCmd, statsCmd, listCmd, showCmd, sessionsCmd, treeCmd, distillCmd, factsCmd)
	if err := root.Execute(); err != nil {
		switch {
		case errors.Is(err, distill.ErrCircuitBreaker):
			// runDistill already explained the stop and how to resume —
			// don't repeat it with a generic "error:" prefix. Exit code 2
			// (distinct from 1) lets a wrapper script like
			// bin/distill-backfill.sh tell "this project hit a persistent
			// Ollama problem" apart from an ordinary failure and stop
			// trying the rest of the backlog instead of hammering a dead
			// endpoint project after project.
			os.Exit(2)
		case errors.Is(err, context.Canceled):
			// Likewise already explained by runDistill; SIGINT/SIGTERM
			// already reached the whole process group, so there's nothing
			// left for a wrapper script to specially detect here.
			os.Exit(130)
		default:
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
	}
}

func runEmbed(dbPath string) error {
	d, err := db.Open(dbPath)
	if err != nil {
		return err
	}
	defer d.Close()
	emb := embed.NewClient()
	if !emb.Available() {
		return fmt.Errorf("ollama unavailable — start it and pull bge-m3:latest")
	}
	modelTag := embed.ModelTag(emb)
	pending, err := db.ChunksNeedingEmbedding(d, modelTag)
	if err != nil {
		return err
	}
	var n, failed int
	for _, p := range pending {
		vec, err := emb.Embed(context.Background(), p.Content)
		if err != nil {
			failed++
			continue
		}
		if err := db.InsertEmbedding(d, p.ID, embed.EncodeVector(vec), modelTag); err != nil {
			failed++
			continue
		}
		n++
	}
	fmt.Printf("Embedded %d pending chunks.\n", n)
	if failed > 0 {
		fmt.Fprintf(os.Stderr, "warn: %d chunks failed to embed\n", failed)
	}
	return nil
}

func runDistill(dbPath string, threshold float64, model string, concurrency, limit, retries, circuitBreaker, contextCap, batch int) error {
	d, err := db.Open(dbPath)
	if err != nil {
		return err
	}
	defer d.Close()
	cli := distill.NewClientWithModel(model)
	if !cli.Available() {
		return fmt.Errorf("ollama unavailable — start it and pull the distill model (OLLAMA_DISTILL_MODEL)")
	}
	start := time.Now()
	// SIGINT/SIGTERM cancel the context passed to distill.Run instead of
	// killing the process outright: Run stops dispatching new chunks but
	// lets whatever's already in flight finish and get written, so a
	// Ctrl-C mid-run never loses a chunk that had already succeeded — it's
	// just picked up again (ChunksWithoutFacts) on the next invocation.
	ctx, stopSignal := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignal()
	// distill is otherwise a manual, non-time-boxed command, explicitly
	// exempt from mine's 50s/Stop-hook budget (NFR-4).
	res, err := distill.Run(ctx, d, cli, distill.Config{
		Threshold: threshold, ContextCap: contextCap, Concurrency: concurrency, Limit: limit,
		MaxRetries: retries, CircuitBreaker: circuitBreaker, BatchSize: batch,
		OnProgress: func(done, total int, res distill.Result) {
			fmt.Fprintf(os.Stderr, "\rdistill: %d/%d chunks (%d facts, %d below threshold, %d failed) [%s]",
				done, total, res.FactsInserted, res.BelowThreshold, res.Failed, time.Since(start).Round(time.Second))
		},
	})
	fmt.Fprintln(os.Stderr)
	// Print what happened even on early stop — done, ErrCircuitBreaker, and
	// ctx.Err() (Ctrl-C) all leave real, durable progress worth reporting,
	// not just a bare error. A generic error (e.g. ChunksWithoutFacts
	// failing before any chunk was even dispatched) gets none of this —
	// printing "Distilled 0 chunks" right before "error: ..." would read
	// as a spurious success line for a run that never started.
	if err == nil || errors.Is(err, distill.ErrCircuitBreaker) || errors.Is(err, context.Canceled) {
		fmt.Printf("Distilled %d chunks: %d facts stored, %d below threshold, %d superseded\n",
			res.ChunksDistilled, res.FactsInserted, res.BelowThreshold, res.Superseded)
		if res.Failed > 0 {
			fmt.Fprintf(os.Stderr, "warn: %d chunks failed to distill\n", res.Failed)
		}
	}
	switch {
	case errors.Is(err, distill.ErrCircuitBreaker):
		fmt.Fprintf(os.Stderr, "stopped: %v — likely a persistent Ollama problem (quota exhausted, endpoint down), not a blip\n", err)
		fmt.Fprintln(os.Stderr, "re-run the same command later to continue from here")
		return err
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(os.Stderr, "stopped: interrupted — re-run the same command later to continue from here")
		return err
	case err != nil:
		return err
	}
	return nil
}

func printResults(res []internal.SearchResult, usedEmbeddings, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	if !usedEmbeddings {
		fmt.Println("(embedding unavailable — FTS5 keyword results only)")
	}
	for _, r := range res {
		fmt.Printf("[%s | %s]\n%s\n%s\n", r.SessionDate, r.Role, snippet(r.Content),
			"──────────────────────────────────────────────────────")
	}
	if len(res) == 0 {
		fmt.Println("(no results)")
	}
	return nil
}

func snippet(s string) string {
	const max = 200
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	cut := string(runes[:max])
	if i := strings.LastIndex(cut, " "); i > 0 {
		cut = cut[:i]
	}
	return cut + "…"
}

func printChunks(res []internal.ChunkSummary, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	for _, c := range res {
		fmt.Printf("[%d | %s | %s]\n%s\n%s\n", c.ID, c.SessionDate, c.Role, snippet(c.Content),
			"──────────────────────────────────────────────────────")
	}
	if len(res) == 0 {
		fmt.Println("(no results)")
	}
	return nil
}

func printChunkDetail(chunk internal.ChunkSummary, chunkFacts []internal.Fact, asJSON bool) error {
	if asJSON {
		out := struct {
			Chunk internal.ChunkSummary `json:"chunk"`
			Facts []internal.Fact       `json:"facts"`
		}{chunk, chunkFacts}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	fmt.Printf("[chunk %d | %s | %s | session %s]\n%s\n", chunk.ID, chunk.SessionDate, chunk.Role,
		chunk.SessionID, chunk.Content)
	if len(chunkFacts) > 0 {
		fmt.Printf("\nFacts distilled from this chunk: %d\n", len(chunkFacts))
		for _, f := range chunkFacts {
			fmt.Printf("  [%d] %s | %s | %s (confidence %.2f)%s\n",
				f.ID, f.Subject, f.Predicate, f.Object, f.Confidence, factStatusSuffix(f))
		}
	}
	return nil
}

func printDays(res []internal.DaySummary, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	for _, s := range res {
		fmt.Printf("%s  %5d chunks  (%d embedded, %d distilled, %d sessions)\n",
			s.SessionDate, s.Chunks, s.Embedded, s.Distilled, s.Sessions)
	}
	if len(res) == 0 {
		fmt.Println("(no results)")
	}
	return nil
}

func printSessions(res []internal.SessionSummary, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	for _, s := range res {
		fmt.Printf("%s  %5d chunks  %s → %s  (%d embedded, %d distilled)\n",
			s.SessionID, s.Chunks, s.FirstDate, s.LastDate, s.Embedded, s.Distilled)
	}
	if len(res) == 0 {
		fmt.Println("(no results)")
	}
	return nil
}

func printFacts(res []internal.Fact, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	for _, f := range res {
		fmt.Printf("[%d] %s | %s | %s (confidence %.2f)%s\n",
			f.ID, f.Subject, f.Predicate, f.Object, f.Confidence, factStatusSuffix(f))
	}
	if len(res) == 0 {
		fmt.Println("(no results)")
	}
	return nil
}

func printFactDetail(fact internal.Fact, incoming, outgoing []internal.Fact, asJSON bool) error {
	if asJSON {
		out := struct {
			Fact     internal.Fact   `json:"fact"`
			Incoming []internal.Fact `json:"incoming"`
			Outgoing []internal.Fact `json:"outgoing"`
		}{fact, incoming, outgoing}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}
	fmt.Printf("[%d] %s | %s | %s (confidence %.2f)%s\n",
		fact.ID, fact.Subject, fact.Predicate, fact.Object, fact.Confidence, factStatusSuffix(fact))
	if len(incoming) > 0 {
		fmt.Println("Superseded by this fact:")
		for _, f := range incoming {
			fmt.Printf("  [%d] %s | %s | %s\n", f.ID, f.Subject, f.Predicate, f.Object)
		}
	}
	if len(outgoing) > 0 {
		fmt.Println("Superseded by:")
		for _, f := range outgoing {
			fmt.Printf("  [%d] %s | %s | %s\n", f.ID, f.Subject, f.Predicate, f.Object)
		}
	}
	return nil
}

func factStatusSuffix(f internal.Fact) string {
	if f.Until == nil {
		return ""
	}
	if f.SupersededBy != nil {
		return fmt.Sprintf(" [tombstoned %s, superseded by %d]", *f.Until, *f.SupersededBy)
	}
	return fmt.Sprintf(" [tombstoned %s]", *f.Until)
}
