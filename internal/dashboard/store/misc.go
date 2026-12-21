package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---------------------------------------------------------------- audit

// InsertAudit appends an audit entry.
func (q *Q) InsertAudit(ctx context.Context, e *AuditEntry) error {
	if e.Detail == nil {
		e.Detail = map[string]any{}
	}
	_, err := q.q.Exec(ctx, `INSERT INTO audit_log (actor_id, actor_email, action, target_type, target_id, ip, detail)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, e.ActorID, e.ActorEmail, e.Action, e.TargetType, e.TargetID, e.IP, e.Detail)
	return mapErr(err)
}

// AuditFilter selects audit entries.
type AuditFilter struct {
	Limit        int
	Before       int64
	ActionPrefix string
	ActorID      string
}

// ListAudit returns audit entries newest first.
func (q *Q) ListAudit(ctx context.Context, f AuditFilter) ([]*AuditEntry, error) {
	sql := `SELECT id, at, actor_id::text, actor_email, action, target_type, target_id, ip, detail FROM audit_log WHERE true`
	var args []any
	if f.Before > 0 {
		args = append(args, f.Before)
		sql += fmt.Sprintf(` AND id < $%d`, len(args))
	}
	if f.ActionPrefix != "" {
		args = append(args, likeEscape(f.ActionPrefix)+"%")
		sql += fmt.Sprintf(` AND action LIKE $%d`, len(args))
	}
	if f.ActorID != "" {
		args = append(args, f.ActorID)
		sql += fmt.Sprintf(` AND actor_id = $%d`, len(args))
	}
	args = append(args, f.Limit)
	sql += fmt.Sprintf(` ORDER BY id DESC LIMIT $%d`, len(args))
	rows, err := q.q.Query(ctx, sql, args...)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	out := []*AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.ID, &e.At, &e.ActorID, &e.ActorEmail, &e.Action, &e.TargetType, &e.TargetID, &e.IP, &e.Detail); err != nil {
			return nil, mapErr(err)
		}
		out = append(out, &e)
	}
	return out, mapErr(rows.Err())
}

func likeEscape(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' || s[i] == '_' || s[i] == '\\' {
			out = append(out, '\\')
		}
		out = append(out, s[i])
	}
	return string(out)
}

// ---------------------------------------------------------------- usage

// AddUsage upserts usage increments.
func (q *Q) AddUsage(ctx context.Context, deltas []UsageDelta) error {
	if len(deltas) == 0 {
		return nil
	}
	b := &pgx.Batch{}
	for _, d := range deltas {
		codes := d.ErrorCodes
		if codes == nil {
			codes = map[string]int64{}
		}
		codesJSON, err := json.Marshal(codes)
		if err != nil {
			return err
		}
		// error_codes merges per key: existing counts plus the new ones.
		b.Queue(`INSERT INTO usage_hourly (hour, api_key_id, deployment_id, user_id, slug, requests, errors, prompt_tokens, completion_tokens, latency_ms_sum, error_codes)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
			ON CONFLICT (hour, api_key_id, deployment_id) DO UPDATE SET
				requests = usage_hourly.requests + EXCLUDED.requests, errors = usage_hourly.errors + EXCLUDED.errors,
				prompt_tokens = usage_hourly.prompt_tokens + EXCLUDED.prompt_tokens,
				completion_tokens = usage_hourly.completion_tokens + EXCLUDED.completion_tokens,
				latency_ms_sum = usage_hourly.latency_ms_sum + EXCLUDED.latency_ms_sum, slug = EXCLUDED.slug,
				error_codes = COALESCE((SELECT jsonb_object_agg(c.key, c.n) FROM (
					SELECT e.key, sum(e.value::bigint) AS n
					FROM (SELECT * FROM jsonb_each_text(usage_hourly.error_codes) UNION ALL SELECT * FROM jsonb_each_text(EXCLUDED.error_codes)) e
					GROUP BY e.key) c), '{}'::jsonb)`,
			d.Hour.UTC().Truncate(time.Hour), d.APIKeyID, d.DeploymentID, d.UserID, d.Slug, d.Requests, d.Errors,
			d.PromptTokens, d.CompletionTokens, d.LatencyMSSum, codesJSON)
	}
	type batcher interface {
		SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults
	}
	bq, ok := q.q.(batcher)
	if !ok {
		return fmt.Errorf("store: batch not supported")
	}
	return mapErr(bq.SendBatch(ctx, b).Close())
}

// UsageFilter selects usage rows.
type UsageFilter struct {
	From, To     time.Time
	GroupBy      string // hour | day | total
	UserID       string // "" = all users
	DeploymentID string
	APIKeyID     string
}

// QueryUsage aggregates usage. Rows are grouped by bucket, deployment and key.
func (q *Q) QueryUsage(ctx context.Context, f UsageFilter) ([]UsageRow, error) {
	bucket := `NULL::timestamptz`
	switch f.GroupBy {
	case "hour":
		bucket = `u.hour`
	case "day":
		bucket = `date_trunc('day', u.hour, 'UTC')`
	}
	args := []any{f.From, f.To}
	where := `u.hour >= $1 AND u.hour < $2`
	if f.UserID != "" {
		args = append(args, f.UserID)
		where += fmt.Sprintf(` AND u.user_id = $%d`, len(args))
	}
	if f.DeploymentID != "" {
		args = append(args, f.DeploymentID)
		where += fmt.Sprintf(` AND u.deployment_id = $%d`, len(args))
	}
	if f.APIKeyID != "" {
		args = append(args, f.APIKeyID)
		where += fmt.Sprintf(` AND u.api_key_id = $%d`, len(args))
	}
	sql := `SELECT ` + bucket + ` AS b, u.deployment_id::text, max(u.slug), u.api_key_id::text, COALESCE(max(k.name), ''), max(u.user_id::text),
		sum(u.requests), sum(u.errors), sum(u.prompt_tokens), sum(u.completion_tokens), sum(u.latency_ms_sum),
		COALESCE(jsonb_agg(u.error_codes) FILTER (WHERE u.error_codes <> '{}'::jsonb), '[]'::jsonb)
		FROM usage_hourly u LEFT JOIN api_keys k ON k.id = u.api_key_id
		WHERE ` + where + ` GROUP BY b, u.deployment_id, u.api_key_id ORDER BY b NULLS FIRST, 3, 5`
	rows, err := q.q.Query(ctx, sql, args...)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	out := []UsageRow{}
	for rows.Next() {
		var r UsageRow
		var dep, key, user string
		var lat int64
		var codesRaw []byte
		if err := rows.Scan(&r.Bucket, &dep, &r.Slug, &key, &r.APIKeyName, &user, &r.Requests, &r.Errors, &r.PromptTokens, &r.CompletionTokens, &lat, &codesRaw); err != nil {
			return nil, mapErr(err)
		}
		var perHour []map[string]int64
		if err := json.Unmarshal(codesRaw, &perHour); err != nil {
			return nil, fmt.Errorf("store: usage error_codes: %w", err)
		}
		for _, m := range perHour {
			for code, n := range m {
				if r.ErrorCodes == nil {
					r.ErrorCodes = map[string]int64{}
				}
				r.ErrorCodes[code] += n
			}
		}
		r.DeploymentID, r.UserID = &dep, &user
		if key != NilUUID {
			r.APIKeyID = &key
		}
		if r.Requests > 0 {
			r.AvgLatencyMS = float64(lat) / float64(r.Requests)
		}
		out = append(out, r)
	}
	return out, mapErr(rows.Err())
}

// ---------------------------------------------------------------- settings

// GetSettings returns the settings (defaults if never saved). Unknown or
// missing fields fall back to defaults.
func (q *Q) GetSettings(ctx context.Context) (Settings, error) {
	s := DefaultSettings()
	var raw []byte
	err := q.q.QueryRow(ctx, `SELECT data FROM settings WHERE id = 1`).Scan(&raw)
	if err == pgx.ErrNoRows {
		return s, nil
	}
	if err != nil {
		return s, mapErr(err)
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return DefaultSettings(), nil
	}
	return s, nil
}

// PutSettings stores the settings.
func (q *Q) PutSettings(ctx context.Context, s Settings) error {
	_, err := q.q.Exec(ctx, `INSERT INTO settings (id, data) VALUES (1, $1) ON CONFLICT (id) DO UPDATE SET data = EXCLUDED.data`, s)
	return mapErr(err)
}
