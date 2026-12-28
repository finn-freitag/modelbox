package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
)

const userCols = `id::text, email, name, role, disabled, must_change_password, password_hash, created_at, updated_at, last_login_at`

func scanUser(r pgx.Row) (*User, error) {
	var u User
	if err := r.Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.Disabled, &u.MustChangePassword, &u.PasswordHash, &u.CreatedAt, &u.UpdatedAt, &u.LastLoginAt); err != nil {
		return nil, mapErr(err)
	}
	return &u, nil
}

// CreateUser inserts u (ID must be set).
func (q *Q) CreateUser(ctx context.Context, u *User) error {
	return mapErr(q.q.QueryRow(ctx, `INSERT INTO users (id, email, name, role, password_hash, disabled, must_change_password)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING created_at, updated_at`,
		u.ID, u.Email, u.Name, u.Role, u.PasswordHash, u.Disabled, u.MustChangePassword).Scan(&u.CreatedAt, &u.UpdatedAt))
}

// GetUser returns a user by id.
func (q *Q) GetUser(ctx context.Context, id string) (*User, error) {
	return scanUser(q.q.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE id = $1`, id))
}

// GetUserByEmail returns a user by e-mail (case-insensitive).
func (q *Q) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	return scanUser(q.q.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE lower(email) = lower($1)`, email))
}

// ListUsers returns all users ordered by e-mail.
func (q *Q) ListUsers(ctx context.Context) ([]*User, error) {
	rows, err := q.q.Query(ctx, `SELECT `+userCols+` FROM users ORDER BY lower(email)`)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	var out []*User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, mapErr(rows.Err())
}

// CountUsers returns the number of users.
func (q *Q) CountUsers(ctx context.Context) (int, error) {
	var n int
	return n, mapErr(q.q.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n))
}

// LockAdmins locks all enabled admin rows (FOR UPDATE) and returns their ids;
// used inside a transaction to enforce "at least one enabled admin".
func (q *Q) LockAdmins(ctx context.Context) ([]string, error) {
	rows, err := q.q.Query(ctx, `SELECT id::text FROM users WHERE role = 'admin' AND NOT disabled FOR UPDATE`)
	if err != nil {
		return nil, mapErr(err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// UpdateUser stores name, role, disabled and password hash of u.
func (q *Q) UpdateUser(ctx context.Context, u *User) error {
	return mapErr(q.q.QueryRow(ctx, `UPDATE users SET name = $2, role = $3, disabled = $4, password_hash = $5, must_change_password = $6, updated_at = now()
		WHERE id = $1 RETURNING updated_at`, u.ID, u.Name, u.Role, u.Disabled, u.PasswordHash, u.MustChangePassword).Scan(&u.UpdatedAt))
}

// DeleteUser deletes a user.
func (q *Q) DeleteUser(ctx context.Context, id string) error {
	return notFoundIfZero(q.q.Exec(ctx, `DELETE FROM users WHERE id = $1`, id))
}

// TouchLogin records a successful login.
func (q *Q) TouchLogin(ctx context.Context, id string) error {
	_, err := q.q.Exec(ctx, `UPDATE users SET last_login_at = now() WHERE id = $1`, id)
	return mapErr(err)
}

// ---------------------------------------------------------------- sessions

// CreateSession stores a session by token hash.
func (q *Q) CreateSession(ctx context.Context, tokenHash, userID string, expires time.Time, ip, ua string) error {
	if len(ua) > 256 {
		ua = ua[:256]
	}
	_, err := q.q.Exec(ctx, `INSERT INTO sessions (token_hash, user_id, expires_at, ip, user_agent) VALUES ($1, $2, $3, $4, $5)`,
		tokenHash, userID, expires, ip, ua)
	return mapErr(err)
}

// SessionUser returns the user of a valid session (not expired absolutely,
// not idle longer than idle) and slides its last_seen_at. Disabled users get
// ErrNotFound.
func (q *Q) SessionUser(ctx context.Context, tokenHash string, idle time.Duration) (*User, error) {
	u, err := scanUser(q.q.QueryRow(ctx, `WITH s AS (
			UPDATE sessions SET last_seen_at = now()
			WHERE token_hash = $1 AND expires_at > now() AND last_seen_at > now() - make_interval(secs => $2)
			RETURNING user_id)
		SELECT `+prefixed("u.", userCols)+` FROM users u JOIN s ON s.user_id = u.id WHERE NOT u.disabled`,
		tokenHash, idle.Seconds()))
	return u, err
}

// SessionUserPeek is SessionUser without extending the session (used to
// re-validate long-lived event streams).
func (q *Q) SessionUserPeek(ctx context.Context, tokenHash string, idle time.Duration) (*User, error) {
	return scanUser(q.q.QueryRow(ctx, `SELECT `+prefixed("u.", userCols)+` FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = $1 AND s.expires_at > now() AND s.last_seen_at > now() - make_interval(secs => $2) AND NOT u.disabled`,
		tokenHash, idle.Seconds()))
}

// DeleteSession deletes one session.
func (q *Q) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := q.q.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash)
	return mapErr(err)
}

// DeleteUserSessions deletes all sessions of a user except keepHash.
func (q *Q) DeleteUserSessions(ctx context.Context, userID, keepHash string) error {
	_, err := q.q.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1 AND token_hash <> $2`, userID, keepHash)
	return mapErr(err)
}

// PurgeSessions deletes expired and idle sessions.
func (q *Q) PurgeSessions(ctx context.Context, idle time.Duration) (int64, error) {
	tag, err := q.q.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= now() OR last_seen_at <= now() - make_interval(secs => $1)`, idle.Seconds())
	return tag.RowsAffected(), mapErr(err)
}

// ---------------------------------------------------------------- api keys

const keyCols = `k.id::text, k.user_id::text, u.email, k.name, k.prefix, k.key_hash, k.scopes, k.all_models,
	k.deployment_ids::text[], k.expires_at, k.rate_limit_per_minute, k.model_rate_limits, k.last_used_at, k.created_at`

func scanKey(r pgx.Row) (*APIKey, error) {
	var k APIKey
	if err := r.Scan(&k.ID, &k.UserID, &k.UserEmail, &k.Name, &k.Prefix, &k.Hash, &k.Scopes, &k.AllModels,
		&k.DeploymentIDs, &k.ExpiresAt, &k.RateLimitPerMinute, &k.ModelRateLimits, &k.LastUsedAt, &k.CreatedAt); err != nil {
		return nil, mapErr(err)
	}
	if k.DeploymentIDs == nil {
		k.DeploymentIDs = []string{}
	}
	return &k, nil
}

// CreateAPIKey inserts k (ID and Hash must be set).
func (q *Q) CreateAPIKey(ctx context.Context, k *APIKey) error {
	if k.DeploymentIDs == nil {
		k.DeploymentIDs = []string{}
	}
	if k.ModelRateLimits == nil {
		k.ModelRateLimits = map[string]int{}
	}
	return mapErr(q.q.QueryRow(ctx, `INSERT INTO api_keys (id, user_id, name, prefix, key_hash, scopes, all_models, deployment_ids, expires_at, rate_limit_per_minute, model_rate_limits)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::uuid[], $9, $10, $11) RETURNING created_at`,
		k.ID, k.UserID, k.Name, k.Prefix, k.Hash, k.Scopes, k.AllModels, k.DeploymentIDs, k.ExpiresAt, k.RateLimitPerMinute, k.ModelRateLimits).Scan(&k.CreatedAt))
}

// APIKeyByHash returns a non-expired key and its (enabled) owner.
func (q *Q) APIKeyByHash(ctx context.Context, hash string) (*APIKey, *User, error) {
	row := q.q.QueryRow(ctx, `SELECT `+keyCols+`, `+prefixed("u.", userCols)+`
		FROM api_keys k JOIN users u ON u.id = k.user_id
		WHERE k.key_hash = $1 AND (k.expires_at IS NULL OR k.expires_at > now()) AND NOT u.disabled`, hash)
	var k APIKey
	var u User
	if err := row.Scan(&k.ID, &k.UserID, &k.UserEmail, &k.Name, &k.Prefix, &k.Hash, &k.Scopes, &k.AllModels,
		&k.DeploymentIDs, &k.ExpiresAt, &k.RateLimitPerMinute, &k.ModelRateLimits, &k.LastUsedAt, &k.CreatedAt,
		&u.ID, &u.Email, &u.Name, &u.Role, &u.Disabled, &u.MustChangePassword, &u.PasswordHash, &u.CreatedAt, &u.UpdatedAt, &u.LastLoginAt); err != nil {
		return nil, nil, mapErr(err)
	}
	return &k, &u, nil
}

// APIKeyByID returns a non-expired key and its (enabled) owner by id.
func (q *Q) APIKeyByID(ctx context.Context, id string) (*APIKey, *User, error) {
	row := q.q.QueryRow(ctx, `SELECT `+keyCols+`, `+prefixed("u.", userCols)+`
		FROM api_keys k JOIN users u ON u.id = k.user_id
		WHERE k.id = $1 AND (k.expires_at IS NULL OR k.expires_at > now()) AND NOT u.disabled`, id)
	var k APIKey
	var u User
	if err := row.Scan(&k.ID, &k.UserID, &k.UserEmail, &k.Name, &k.Prefix, &k.Hash, &k.Scopes, &k.AllModels,
		&k.DeploymentIDs, &k.ExpiresAt, &k.RateLimitPerMinute, &k.ModelRateLimits, &k.LastUsedAt, &k.CreatedAt,
		&u.ID, &u.Email, &u.Name, &u.Role, &u.Disabled, &u.MustChangePassword, &u.PasswordHash, &u.CreatedAt, &u.UpdatedAt, &u.LastLoginAt); err != nil {
		return nil, nil, mapErr(err)
	}
	return &k, &u, nil
}

// ListAPIKeys returns keys of userID, or all keys when userID is empty.
func (q *Q) ListAPIKeys(ctx context.Context, userID string) ([]*APIKey, error) {
	sql := `SELECT ` + keyCols + ` FROM api_keys k JOIN users u ON u.id = k.user_id`
	var args []any
	if userID != "" {
		sql += ` WHERE k.user_id = $1`
		args = append(args, userID)
	}
	rows, err := q.q.Query(ctx, sql+` ORDER BY k.created_at DESC`, args...)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	out := []*APIKey{}
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, mapErr(rows.Err())
}

// GetAPIKey returns one key.
func (q *Q) GetAPIKey(ctx context.Context, id string) (*APIKey, error) {
	return scanKey(q.q.QueryRow(ctx, `SELECT `+keyCols+` FROM api_keys k JOIN users u ON u.id = k.user_id WHERE k.id = $1`, id))
}

// UpdateAPIKey stores name, scopes, models, expiry and rate limits of k.
func (q *Q) UpdateAPIKey(ctx context.Context, k *APIKey) error {
	if k.DeploymentIDs == nil {
		k.DeploymentIDs = []string{}
	}
	if k.ModelRateLimits == nil {
		k.ModelRateLimits = map[string]int{}
	}
	return notFoundIfZero(q.q.Exec(ctx, `UPDATE api_keys SET name = $2, scopes = $3, all_models = $4, deployment_ids = $5::uuid[],
		expires_at = $6, rate_limit_per_minute = $7, model_rate_limits = $8 WHERE id = $1`,
		k.ID, k.Name, k.Scopes, k.AllModels, k.DeploymentIDs, k.ExpiresAt, k.RateLimitPerMinute, k.ModelRateLimits))
}

// RotateAPIKey replaces the secret (prefix and hash) of a key.
func (q *Q) RotateAPIKey(ctx context.Context, id, prefix, hash string) error {
	return notFoundIfZero(q.q.Exec(ctx, `UPDATE api_keys SET prefix = $2, key_hash = $3 WHERE id = $1`, id, prefix, hash))
}

// DeleteAPIKey deletes a key.
func (q *Q) DeleteAPIKey(ctx context.Context, id string) error {
	return notFoundIfZero(q.q.Exec(ctx, `DELETE FROM api_keys WHERE id = $1`, id))
}

// CountUserAPIKeys returns the number of keys a user owns.
func (q *Q) CountUserAPIKeys(ctx context.Context, userID string) (int, error) {
	var n int
	return n, mapErr(q.q.QueryRow(ctx, `SELECT count(*) FROM api_keys WHERE user_id = $1`, userID).Scan(&n))
}

// DeleteUserAPIKeys deletes all keys of a user and returns their ids.
func (q *Q) DeleteUserAPIKeys(ctx context.Context, userID string) ([]string, error) {
	rows, err := q.q.Query(ctx, `DELETE FROM api_keys WHERE user_id = $1 RETURNING id::text`, userID)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, mapErr(err)
		}
		ids = append(ids, id)
	}
	return ids, mapErr(rows.Err())
}

// TouchAPIKeys sets last_used_at for the given keys, at most once per
// minute per key (rows updated less than a minute before at are skipped).
func (q *Q) TouchAPIKeys(ctx context.Context, ids []string, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := q.q.Exec(ctx, `UPDATE api_keys SET last_used_at = $2 WHERE id = ANY($1::uuid[])
		AND (last_used_at IS NULL OR last_used_at < $2::timestamptz - interval '1 minute')`, ids, at)
	return mapErr(err)
}

// prefixed prefixes every comma-separated column with p.
func prefixed(p, cols string) string {
	out := ""
	start := 0
	for i := 0; i <= len(cols); i++ {
		if i == len(cols) || cols[i] == ',' {
			c := trimSpace(cols[start:i])
			if out != "" {
				out += ", "
			}
			out += p + c
			start = i + 1
		}
	}
	return out
}

func trimSpace(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\n' || s[0] == '\t') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\n' || s[len(s)-1] == '\t') {
		s = s[:len(s)-1]
	}
	return s
}

var _ = apierr.ErrNotFound
