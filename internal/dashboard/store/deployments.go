package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/finn-freitag/modelbox/internal/catalog/options"
)

const depSelect = `SELECT d.id::text, d.slug, d.name, d.driver, d.template_id, d.template, d.defaults, d.limits,
	d.available_to_all, d.created_by::text, COALESCE(u.email, ''), d.deleting,
	COALESCE((SELECT jsonb_agg(jsonb_build_object('node_id', r.node_id, 'node_name', n.name, 'priority', r.priority, 'revision', r.revision,
		'deleting', r.deleting, 'phase', r.phase, 'progress_bytes', r.progress_bytes, 'total_bytes', r.total_bytes,
		'status_message', r.status_message, 'status_revision', r.status_revision, 'status_updated_at', r.status_updated_at)
		ORDER BY r.priority, r.created_at, n.name, r.node_id)
		FROM deployment_replicas r JOIN nodes n ON n.id = r.node_id WHERE r.deployment_id = d.id), '[]'),
	COALESCE((SELECT array_agg(g.user_id::text ORDER BY g.user_id) FROM deployment_grants g WHERE g.deployment_id = d.id), '{}'),
	d.created_at, d.updated_at
	FROM deployments d LEFT JOIN users u ON u.id = d.created_by`

func scanDeployment(r pgx.Row) (*Deployment, error) {
	var d Deployment
	if err := r.Scan(&d.ID, &d.Slug, &d.Name, &d.Driver, &d.TemplateID, &d.Template, &d.Defaults, &d.Limits,
		&d.AvailableToAll, &d.CreatedBy, &d.CreatedByEmail, &d.Deleting, &d.Replicas, &d.Grants, &d.CreatedAt, &d.UpdatedAt); err != nil {
		return nil, mapErr(err)
	}
	if d.Grants == nil {
		d.Grants = []string{}
	}
	return &d, nil
}

func collectDeployments(rows pgx.Rows, err error) ([]*Deployment, error) {
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	out := []*Deployment{}
	for rows.Next() {
		d, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, mapErr(rows.Err())
}

// GetDeployment returns a deployment by id.
func (q *Q) GetDeployment(ctx context.Context, id string) (*Deployment, error) {
	return scanDeployment(q.q.QueryRow(ctx, depSelect+` WHERE d.id = $1`, id))
}

// GetDeploymentBySlug returns a deployment by slug.
func (q *Q) GetDeploymentBySlug(ctx context.Context, slug string) (*Deployment, error) {
	return scanDeployment(q.q.QueryRow(ctx, depSelect+` WHERE d.slug = $1`, slug))
}

// ListDeployments returns all deployments ordered by slug.
func (q *Q) ListDeployments(ctx context.Context) ([]*Deployment, error) {
	return collectDeployments(q.q.Query(ctx, depSelect+` ORDER BY d.slug`))
}

// ListNodeDeployments returns the deployments with a replica on one node.
func (q *Q) ListNodeDeployments(ctx context.Context, nodeID string) ([]*Deployment, error) {
	return collectDeployments(q.q.Query(ctx, depSelect+` WHERE EXISTS (SELECT 1 FROM deployment_replicas x WHERE x.deployment_id = d.id AND x.node_id = $1)
		ORDER BY d.slug`, nodeID))
}

// SlugTaken reports whether a slug is in use.
func (q *Q) SlugTaken(ctx context.Context, slug string) (bool, error) {
	var ok bool
	return ok, mapErr(q.q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE slug = $1)`, slug).Scan(&ok))
}

// CountTemplateDeployments returns deployments per template id.
func (q *Q) CountTemplateDeployments(ctx context.Context) (map[string]int, error) {
	rows, err := q.q.Query(ctx, `SELECT template_id, count(*) FROM deployments WHERE template_id IS NOT NULL GROUP BY template_id`)
	if err != nil {
		return nil, mapErr(err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, mapErr(err)
		}
		out[id] = n
	}
	return out, mapErr(rows.Err())
}

// CreateDeployment inserts d (ID set by the caller) with its replicas (NodeID,
// Priority and Revision set by the caller) and grants.
func (q *Q) CreateDeployment(ctx context.Context, d *Deployment) error {
	if d.Defaults == nil {
		d.Defaults = map[string]any{}
	}
	if d.Limits == nil {
		d.Limits = options.Limits{}
	}
	if err := q.q.QueryRow(ctx, `INSERT INTO deployments (id, slug, name, driver, template_id, template, defaults, limits,
		available_to_all, created_by) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING created_at, updated_at`,
		d.ID, d.Slug, d.Name, d.Driver, d.TemplateID, d.Template, d.Defaults, d.Limits, d.AvailableToAll,
		d.CreatedBy).Scan(&d.CreatedAt, &d.UpdatedAt); err != nil {
		return mapErr(err)
	}
	for _, r := range d.Replicas {
		if err := q.PutReplica(ctx, d.ID, r); err != nil {
			return err
		}
	}
	return q.SetGrants(ctx, d.ID, d.Grants)
}

// UpdateDeployment stores the editable fields of d (not its replicas).
func (q *Q) UpdateDeployment(ctx context.Context, d *Deployment) error {
	return notFoundIfZero(q.q.Exec(ctx, `UPDATE deployments SET slug = $2, name = $3, defaults = $4, limits = $5, available_to_all = $6,
		updated_at = now() WHERE id = $1`, d.ID, d.Slug, d.Name, d.Defaults, d.Limits, d.AvailableToAll))
}

// PutReplica adds a replica or updates its priority and revision. A replica
// that was being removed is wanted again and starts over as pending.
func (q *Q) PutReplica(ctx context.Context, deploymentID string, r Replica) error {
	_, err := q.q.Exec(ctx, `INSERT INTO deployment_replicas AS x (deployment_id, node_id, priority, revision) VALUES ($1, $2, $3, $4)
		ON CONFLICT (deployment_id, node_id) DO UPDATE SET priority = EXCLUDED.priority, revision = EXCLUDED.revision,
			phase = CASE WHEN x.deleting THEN 'pending' ELSE x.phase END, deleting = false`,
		deploymentID, r.NodeID, r.Priority, r.Revision)
	return mapErr(err)
}

// MarkReplicaDeleting flags one replica for removal.
func (q *Q) MarkReplicaDeleting(ctx context.Context, deploymentID, nodeID string, revision int64) error {
	return notFoundIfZero(q.q.Exec(ctx, `UPDATE deployment_replicas SET deleting = true, phase = 'removing', revision = $3,
		status_updated_at = now() WHERE deployment_id = $1 AND node_id = $2`, deploymentID, nodeID, revision))
}

// MarkDeploymentDeleting flags a deployment for removal (its replicas are
// flagged with MarkReplicaDeleting).
func (q *Q) MarkDeploymentDeleting(ctx context.Context, id string) error {
	return notFoundIfZero(q.q.Exec(ctx, `UPDATE deployments SET deleting = true, updated_at = now() WHERE id = $1`, id))
}

// DeleteDeployment deletes a deployment row (and its replicas).
func (q *Q) DeleteDeployment(ctx context.Context, id string) error {
	return notFoundIfZero(q.q.Exec(ctx, `DELETE FROM deployments WHERE id = $1`, id))
}

// DeleteReplica deletes the row of a removed replica.
func (q *Q) DeleteReplica(ctx context.Context, deploymentID, nodeID string) error {
	return notFoundIfZero(q.q.Exec(ctx, `DELETE FROM deployment_replicas WHERE deployment_id = $1 AND node_id = $2`, deploymentID, nodeID))
}

// SettleDeployment brings a deployment in line with its remaining replicas
// after one was deleted: without any replica the deployment is deleted
// (gone = true); when all remaining ones are being removed it is flagged as
// deleting too. The row lock serializes concurrent removals on different
// nodes, so the last one always sees that it is the last.
func (q *Q) SettleDeployment(ctx context.Context, id string) (gone bool, err error) {
	if _, err := q.q.Exec(ctx, `SELECT 1 FROM deployments WHERE id = $1 FOR UPDATE`, id); err != nil {
		return false, mapErr(err)
	}
	tag, err := q.q.Exec(ctx, `DELETE FROM deployments d WHERE d.id = $1
		AND NOT EXISTS (SELECT 1 FROM deployment_replicas r WHERE r.deployment_id = d.id)`, id)
	if err != nil {
		return false, mapErr(err)
	}
	if tag.RowsAffected() > 0 {
		return true, nil
	}
	_, err = q.q.Exec(ctx, `UPDATE deployments d SET deleting = true WHERE d.id = $1
		AND NOT EXISTS (SELECT 1 FROM deployment_replicas r WHERE r.deployment_id = d.id AND NOT r.deleting)`, id)
	return false, mapErr(err)
}

// UpdateReplicaStatus stores a status reported by the node. It returns
// false if the node has no replica of the deployment.
func (q *Q) UpdateReplicaStatus(ctx context.Context, nodeID, id, phase string, progress, total int64, msg string, rev int64) (bool, error) {
	msg = TruncateUTF8(msg, 2000)
	tag, err := q.q.Exec(ctx, `UPDATE deployment_replicas SET phase = CASE WHEN deleting THEN 'removing' ELSE $3 END, progress_bytes = $4,
		total_bytes = $5, status_message = $6, status_revision = $7, status_updated_at = now() WHERE deployment_id = $1 AND node_id = $2`,
		id, nodeID, phase, progress, total, msg, rev)
	if err != nil {
		return false, mapErr(err)
	}
	return tag.RowsAffected() > 0, nil
}

// SetGrants replaces the grants of a deployment.
func (q *Q) SetGrants(ctx context.Context, deploymentID string, userIDs []string) error {
	if _, err := q.q.Exec(ctx, `DELETE FROM deployment_grants WHERE deployment_id = $1`, deploymentID); err != nil {
		return mapErr(err)
	}
	if len(userIDs) == 0 {
		return nil
	}
	_, err := q.q.Exec(ctx, `INSERT INTO deployment_grants (deployment_id, user_id) SELECT $1, unnest($2::uuid[]) ON CONFLICT DO NOTHING`,
		deploymentID, userIDs)
	return mapErr(err)
}
