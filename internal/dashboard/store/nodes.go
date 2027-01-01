package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
)

const nodeCols = `id::text, name, hostname, advertise_url, agent_version, cert_serial, cert_not_after, prev_cert_serial, renewed_at,
	hardware, drivers, ceilings, limits, usage, loaded_models, revision, connected_at, last_seen_at, created_at`

func scanNode(r pgx.Row) (*Node, error) {
	var n Node
	if err := r.Scan(&n.ID, &n.Name, &n.Hostname, &n.AdvertiseURL, &n.AgentVersion, &n.CertSerial, &n.CertNotAfter,
		&n.PrevCertSerial, &n.RenewedAt, &n.Hardware, &n.Drivers, &n.Ceilings, &n.Limits, &n.Usage, &n.LoadedModels,
		&n.Revision, &n.ConnectedAt, &n.LastSeenAt, &n.CreatedAt); err != nil {
		return nil, mapErr(err)
	}
	if n.Drivers == nil {
		n.Drivers = []DriverInfo{}
	}
	if n.LoadedModels == nil {
		n.LoadedModels = []LoadedModel{}
	}
	if n.Hardware.GPUs == nil {
		n.Hardware.GPUs = []GPU{}
	}
	return &n, nil
}

// GetNode returns a node.
func (q *Q) GetNode(ctx context.Context, id string) (*Node, error) {
	return scanNode(q.q.QueryRow(ctx, `SELECT `+nodeCols+` FROM nodes WHERE id = $1`, id))
}

// GetNodeForUpdate returns a node and locks its row (inside a transaction).
func (q *Q) GetNodeForUpdate(ctx context.Context, id string) (*Node, error) {
	return scanNode(q.q.QueryRow(ctx, `SELECT `+nodeCols+` FROM nodes WHERE id = $1 FOR UPDATE`, id))
}

// ListNodes returns all nodes ordered by name.
func (q *Q) ListNodes(ctx context.Context) ([]*Node, error) {
	rows, err := q.q.Query(ctx, `SELECT `+nodeCols+` FROM nodes ORDER BY name, id`)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	out := []*Node{}
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, mapErr(rows.Err())
}

// CreateNode inserts a freshly enrolled node.
func (q *Q) CreateNode(ctx context.Context, n *Node) error {
	return mapErr(q.q.QueryRow(ctx, `INSERT INTO nodes (id, name, hostname, advertise_url, agent_version, cert_serial, cert_not_after)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING created_at`,
		n.ID, n.Name, n.Hostname, n.AdvertiseURL, n.AgentVersion, n.CertSerial, n.CertNotAfter).Scan(&n.CreatedAt))
}

// SetNodeCert sets a new current certificate (re-enrollment or renewal).
// keepPrev stores the old serial as previous (renewal grace).
func (q *Q) SetNodeCert(ctx context.Context, id, serial string, notAfter time.Time, keepPrev bool, advertiseURL string) error {
	if keepPrev {
		return notFoundIfZero(q.q.Exec(ctx, `UPDATE nodes SET prev_cert_serial = cert_serial, renewed_at = now(), cert_serial = $2, cert_not_after = $3
			WHERE id = $1 AND cert_serial IS NOT NULL`, id, serial, notAfter))
	}
	return notFoundIfZero(q.q.Exec(ctx, `UPDATE nodes SET prev_cert_serial = NULL, renewed_at = NULL, cert_serial = $2, cert_not_after = $3,
		advertise_url = CASE WHEN $4 = '' THEN advertise_url ELSE $4 END WHERE id = $1`, id, serial, notAfter, advertiseURL))
}

// RevokeNode clears the node's certificate serials.
func (q *Q) RevokeNode(ctx context.Context, id string) error {
	return notFoundIfZero(q.q.Exec(ctx, `UPDATE nodes SET cert_serial = NULL, prev_cert_serial = NULL WHERE id = $1`, id))
}

// UpdateNodeHello stores the information of a Hello message.
func (q *Q) UpdateNodeHello(ctx context.Context, n *Node) error {
	return notFoundIfZero(q.q.Exec(ctx, `UPDATE nodes SET hostname = $2, advertise_url = $3, agent_version = $4, hardware = $5,
		drivers = $6, ceilings = $7, connected_at = now(), last_seen_at = now() WHERE id = $1`,
		n.ID, n.Hostname, n.AdvertiseURL, n.AgentVersion, n.Hardware, n.Drivers, n.Ceilings))
}

// UpdateNodeHeartbeat stores a heartbeat.
func (q *Q) UpdateNodeHeartbeat(ctx context.Context, id string, u NodeUsage, loaded []LoadedModel, drivers []DriverInfo) error {
	if loaded == nil {
		loaded = []LoadedModel{}
	}
	if drivers == nil {
		_, err := q.q.Exec(ctx, `UPDATE nodes SET usage = $2, loaded_models = $3, last_seen_at = now() WHERE id = $1`, id, u, loaded)
		return mapErr(err)
	}
	_, err := q.q.Exec(ctx, `UPDATE nodes SET usage = $2, loaded_models = $3, drivers = $4, last_seen_at = now() WHERE id = $1`, id, u, loaded, drivers)
	return mapErr(err)
}

// TouchNode updates last_seen_at.
func (q *Q) TouchNode(ctx context.Context, id string) error {
	_, err := q.q.Exec(ctx, `UPDATE nodes SET last_seen_at = now() WHERE id = $1`, id)
	return mapErr(err)
}

// UpdateNodeSettings stores name and effective limits.
func (q *Q) UpdateNodeSettings(ctx context.Context, id, name string, l Limits) error {
	return notFoundIfZero(q.q.Exec(ctx, `UPDATE nodes SET name = $2, limits = $3 WHERE id = $1`, id, name, l))
}

// AdvanceNodeRevision sets the node revision to max(revision, atLeast)+1
// in one statement and returns it.
func (q *Q) AdvanceNodeRevision(ctx context.Context, id string, atLeast int64) (int64, error) {
	var rev int64
	return rev, mapErr(q.q.QueryRow(ctx, `UPDATE nodes SET revision = GREATEST(revision, $2) + 1 WHERE id = $1 RETURNING revision`, id, atLeast).Scan(&rev))
}

// BumpNodeRevision increments and returns the node revision. Inside a
// transaction the row lock serializes concurrent changes per node.
func (q *Q) BumpNodeRevision(ctx context.Context, id string) (int64, error) {
	var rev int64
	return rev, mapErr(q.q.QueryRow(ctx, `UPDATE nodes SET revision = revision + 1 WHERE id = $1 RETURNING revision`, id).Scan(&rev))
}

// DeleteNode deletes a node (cascades to its replicas; see SettleDeployment).
func (q *Q) DeleteNode(ctx context.Context, id string) error {
	return notFoundIfZero(q.q.Exec(ctx, `DELETE FROM nodes WHERE id = $1`, id))
}

// ---------------------------------------------------------------- enrollment tokens

const tokenCols = `id::text, name, node_id::text, created_by::text, created_at, expires_at, used_at, used_by_node_id::text, bootstrap`

func scanToken(r pgx.Row) (*EnrollToken, error) {
	var t EnrollToken
	if err := r.Scan(&t.ID, &t.Name, &t.NodeID, &t.CreatedBy, &t.CreatedAt, &t.ExpiresAt, &t.UsedAt, &t.UsedByNodeID, &t.Bootstrap); err != nil {
		return nil, mapErr(err)
	}
	return &t, nil
}

// CreateEnrollToken inserts a token by hash.
func (q *Q) CreateEnrollToken(ctx context.Context, t *EnrollToken, hash string) error {
	return mapErr(q.q.QueryRow(ctx, `INSERT INTO enroll_tokens (id, token_hash, name, node_id, created_by, expires_at, bootstrap)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING created_at`,
		t.ID, hash, t.Name, t.NodeID, t.CreatedBy, t.ExpiresAt, t.Bootstrap).Scan(&t.CreatedAt))
}

// EnrollTokenExists reports whether a token with this hash was ever created.
func (q *Q) EnrollTokenExists(ctx context.Context, hash string) (bool, error) {
	var ok bool
	return ok, mapErr(q.q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM enroll_tokens WHERE token_hash = $1)`, hash).Scan(&ok))
}

// ListEnrollTokens returns all tokens, newest first.
func (q *Q) ListEnrollTokens(ctx context.Context) ([]*EnrollToken, error) {
	rows, err := q.q.Query(ctx, `SELECT `+tokenCols+` FROM enroll_tokens ORDER BY created_at DESC`)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	out := []*EnrollToken{}
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, mapErr(rows.Err())
}

// DeleteEnrollToken deletes a token.
func (q *Q) DeleteEnrollToken(ctx context.Context, id string) error {
	return notFoundIfZero(q.q.Exec(ctx, `DELETE FROM enroll_tokens WHERE id = $1`, id))
}

// ConsumeEnrollToken atomically marks an unused, unexpired token as used and
// returns it. Exactly one of any number of concurrent callers succeeds; the
// others get ErrNotFound. Must run in the same transaction that creates the
// node so a failed enrollment does not burn the token.
func (q *Q) ConsumeEnrollToken(ctx context.Context, hash, nodeID string) (*EnrollToken, error) {
	return scanToken(q.q.QueryRow(ctx, `UPDATE enroll_tokens SET used_at = now(), used_by_node_id = COALESCE(node_id, $2::uuid)
		WHERE token_hash = $1 AND used_at IS NULL AND expires_at > now()
		RETURNING `+tokenCols, hash, nodeID))
}

var _ = apierr.ErrNotFound
