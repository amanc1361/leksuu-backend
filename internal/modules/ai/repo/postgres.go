//go:build pgx

package repo

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/leksuu/platform/internal/modules/ai/domain"
)

// PostgresUsageRepo persists usage events in ai_usage_events (migrations
// 0070 + 0072 token columns).
type PostgresUsageRepo struct{ pool *pgxpool.Pool }

func NewPostgresUsageRepo(pool *pgxpool.Pool) *PostgresUsageRepo {
	return &PostgresUsageRepo{pool: pool}
}

// Record appends one ledger row. Units is stored as given: reservations
// pass >= 1, settlements 0 (tokens + cost delta only), releases negative.
func (r *PostgresUsageRepo) Record(ctx context.Context, e domain.UsageEvent) error {
	if e.CreatedAt.IsZero() {
		_, err := r.pool.Exec(ctx,
			`INSERT INTO ai_usage_events (user_id, feature, provider, model, units, est_cost_micro_usd,
			        prompt_tokens, completion_tokens, total_tokens)
			 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
			e.UserID, e.Feature, e.Provider, e.Model, e.Units, e.EstCostMicroUSD,
			e.PromptTokens, e.CompletionTokens, e.TotalTokens)
		return err
	}
	_, err := r.pool.Exec(ctx,
		`INSERT INTO ai_usage_events (user_id, feature, provider, model, units, est_cost_micro_usd,
		        prompt_tokens, completion_tokens, total_tokens, created_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		e.UserID, e.Feature, e.Provider, e.Model, e.Units, e.EstCostMicroUSD,
		e.PromptTokens, e.CompletionTokens, e.TotalTokens, e.CreatedAt)
	return err
}

func (r *PostgresUsageRepo) TotalsSince(ctx context.Context, userID string, since time.Time) (domain.UsageTotals, error) {
	out := domain.UsageTotals{Counts: map[string]int{}, Units: map[string]int{}}
	rows, err := r.pool.Query(ctx,
		`SELECT feature, COALESCE(sum(units),0), COALESCE(sum(units),0), COALESCE(sum(est_cost_micro_usd),0)
		   FROM ai_usage_events
		  WHERE user_id=$1 AND created_at >= $2
		  GROUP BY feature`, userID, since)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var feature string
		var count, units, cost int64
		if err := rows.Scan(&feature, &count, &units, &cost); err != nil {
			return out, err
		}
		out.Counts[feature] = int(count)
		out.Units[feature] = int(units)
		out.EstCostMicroUSD += cost
	}
	return out, rows.Err()
}

func (r *PostgresUsageRepo) TotalsByFeature(ctx context.Context, since time.Time) ([]domain.FeatureTotals, error) {
	rows, err := r.pool.Query(ctx,
		`SELECT feature, COALESCE(sum(units),0), COALESCE(sum(units),0), COALESCE(sum(est_cost_micro_usd),0),
		        COALESCE(sum(prompt_tokens),0), COALESCE(sum(completion_tokens),0), COALESCE(sum(total_tokens),0)
		   FROM ai_usage_events
		  WHERE created_at >= $1
		  GROUP BY feature
		  ORDER BY feature`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.FeatureTotals
	for rows.Next() {
		var t domain.FeatureTotals
		if err := rows.Scan(&t.Feature, &t.Count, &t.Units, &t.EstCostMicroUSD, &t.PromptTokens, &t.CompletionTokens, &t.TotalTokens); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
