package team

import (
	"context"
	"database/sql"
	"strings"
)

// UpdateRunTokenUsage persists cumulative per-run token counts and latest context occupancy on agent_runs.
func (s *Store) UpdateRunTokenUsage(ctx context.Context, runID string, usage RunTokenUsage) error {
	runID = strings.TrimSpace(runID)
	if s == nil || runID == "" {
		return nil
	}
	if usage.InputTokens <= 0 && usage.CachedInputTokens <= 0 && usage.OutputTokens <= 0 &&
		usage.ReasoningOutputTokens <= 0 && usage.ContextTokens <= 0 && usage.ContextWindow <= 0 {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE agent_runs
			SET input_tokens = CASE WHEN ? > input_tokens THEN ? ELSE input_tokens END,
			    cached_input_tokens = CASE WHEN ? > cached_input_tokens THEN ? ELSE cached_input_tokens END,
			    output_tokens = CASE WHEN ? > output_tokens THEN ? ELSE output_tokens END,
			    reasoning_output_tokens = CASE WHEN ? > reasoning_output_tokens THEN ? ELSE reasoning_output_tokens END,
			    context_tokens = CASE WHEN ? > 0 THEN ? ELSE context_tokens END,
			    context_window = CASE WHEN ? > 0 THEN ? ELSE context_window END
			WHERE id = ?
		`,
			usage.InputTokens, usage.InputTokens,
			usage.CachedInputTokens, usage.CachedInputTokens,
			usage.OutputTokens, usage.OutputTokens,
			usage.ReasoningOutputTokens, usage.ReasoningOutputTokens,
			usage.ContextTokens, usage.ContextTokens,
			usage.ContextWindow, usage.ContextWindow,
			runID,
		)
		return err
	})
}

// RecordRunTokenUsage stores live token telemetry for an active agent run.
func (c *Coordinator) RecordRunTokenUsage(ctx context.Context, runID string, usage RunTokenUsage) {
	if c == nil || c.store == nil || strings.TrimSpace(runID) == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = c.store.UpdateRunTokenUsage(ctx, runID, usage)
}
