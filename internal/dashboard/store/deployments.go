package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/finn-freitag/modelbox/internal/catalog/options"
)

const depSelect = `SELECT d.id::text, d.slug, d.name, d.node_id::text, n.name, d.driver, d.template_id, d.template, d.defaults, d.limits,
	d.available_to_all, d.created_by::text, COALESCE(u.email, ''), d.revision, d.deleting, d.phase, d.progress_bytes, d.total_bytes,
	d.status_message, d.status_revision, d.status_updated_at,
	COALESCE((SELECT array_agg(g.user_id::text ORDER BY g.user_id) FROM deployment_grants g WHERE g.deployment_id = d.id), '{}'),
	d.created_at, d.updated_at
	FROM deployments d JOIN nodes n ON n.id = d.node_id LEFT JOIN users u ON u.id = d.created_by`

func scanDeployment(r pgx.Row) (*Deployment, error) {
	var d Deployment
	if err := r.Scan(&d.ID, &d.Slug, &d.Name, &d.NodeID, &d.NodeName, &d.Driver, &d.TemplateID, &d.Template, &d.Defaults, &d.Limits,
		&d.AvailableToAll, &d.CreatedBy, &d.CreatedByEmail, &d.Revision, &d.Deleting, &d.Phase, &d.ProgressBytes, &d.TotalBytes,
		&d.StatusMessage, &d.StatusRevision, &d.StatusUpdatedAt, &d.Grants, &d.CreatedAt, &d.UpdatedAt); err != nil {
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

// ListNodeDeployments returns the deployments of one node.
func (q *Q) ListNodeDeployments(ctx context.Context, nodeID string) ([]*Deployment, error) {
	return collectDeployments(q.q.Query(ctx, depSelect+` WHERE d.node_id = $1 ORDER BY d.slug`, nodeID))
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

// CreateDeployment inserts d (ID, Revision set by the caller) and its grants.
func (q *Q) CreateDeployment(ctx context.Context, d *Deployment) error {
	if d.Defaults == nil {
		d.Defaults = map[string]any{}
	}
	if d.Limits == nil {
		d.Limits = options.Limits{}
	}
	if err := q.q.QueryRow(ctx, `INSERT INTO deployments (id, slug, name, node_id, driver, template_id, template, defaults, limits,
		available_to_all, created_by, revision, phase) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, 'pending')
		RETURNING created_at, updated_at, status_updated_at`,
		d.ID, d.Slug, d.Name, d.NodeID, d.Driver, d.TemplateID, d.Template, d.Defaults, d.Limits, d.AvailableToAll,
		d.CreatedBy, d.Revision).Scan(&d.CreatedAt, &d.UpdatedAt, &d.StatusUpdatedAt); err != nil {
		return mapErr(err)
	}
	d.Phase = PhasePending
	return q.SetGrants(ctx, d.ID, d.Grants)
}

// UpdateDeployment stores the editable fields and revision of d.
func (q *Q) UpdateDeployment(ctx context.Context, d *Deployment) error {
	return notFoundIfZero(q.q.Exec(ctx, `UPDATE deployments SET slug = $2, name = $3, defaults = $4, limits = $5, available_to_all = $6,
		revision = $7, updated_at = now() WHERE id = $1`, d.ID, d.Slug, d.Name, d.Defaults, d.Limits, d.AvailableToAll, d.Revision))
}

// MarkDeploymentDeleting flags a deployment for removal.
func (q *Q) MarkDeploymentDeleting(ctx context.Context, id string, revision int64) error {
	return notFoundIfZero(q.q.Exec(ctx, `UPDATE deployments SET deleting = true, phase = 'removing', revision = $2, updated_at = now(),
		status_updated_at = now() WHERE id = $1`, id, revision))
}

// DeleteDeployment deletes a deployment row.
func (q *Q) DeleteDeployment(ctx context.Context, id string) error {
	return notFoundIfZero(q.q.Exec(ctx, `DELETE FROM deployments WHERE id = $1`, id))
}

// DeleteNodeDeployments deletes all deployments of a node.
func (q *Q) DeleteNodeDeployments(ctx context.Context, nodeID string) error {
	_, err := q.q.Exec(ctx, `DELETE FROM deployments WHERE node_id = $1`, nodeID)
	return mapErr(err)
}

// UpdateDeploymentStatus stores a status reported by the node. It returns
// false if the deployment does not exist (or belongs to another node).
func (q *Q) UpdateDeploymentStatus(ctx context.Context, nodeID, id, phase string, progress, total int64, msg string, rev int64) (bool, error) {
	if len(msg) > 2000 {
		msg = msg[:2000]
	}
	tag, err := q.q.Exec(ctx, `UPDATE deployments SET phase = CASE WHEN deleting THEN 'removing' ELSE $3 END, progress_bytes = $4, total_bytes = $5,
		status_message = $6, status_revision = $7, status_updated_at = now() WHERE id = $1 AND node_id = $2`,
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
