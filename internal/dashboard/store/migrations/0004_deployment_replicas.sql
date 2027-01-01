-- A deployment can run on several nodes: one replica per node, each with its
-- own priority (1 = preferred), control-plane revision and status. The
-- existing single placement of every deployment becomes its first replica.
CREATE TABLE deployment_replicas (
    deployment_id     uuid NOT NULL REFERENCES deployments (id) ON DELETE CASCADE,
    node_id           uuid NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    priority          integer NOT NULL DEFAULT 1,
    revision          bigint NOT NULL DEFAULT 0,
    deleting          boolean NOT NULL DEFAULT false,
    phase             text NOT NULL DEFAULT 'pending',
    progress_bytes    bigint NOT NULL DEFAULT 0,
    total_bytes       bigint NOT NULL DEFAULT 0,
    status_message    text NOT NULL DEFAULT '',
    status_revision   bigint NOT NULL DEFAULT 0,
    status_updated_at timestamptz NOT NULL DEFAULT now(),
    created_at        timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (deployment_id, node_id)
);
CREATE INDEX deployment_replicas_node_idx ON deployment_replicas (node_id);

INSERT INTO deployment_replicas (deployment_id, node_id, priority, revision, deleting, phase, progress_bytes, total_bytes,
    status_message, status_revision, status_updated_at, created_at)
SELECT id, node_id, 1, revision, deleting, phase, progress_bytes, total_bytes, status_message, status_revision, status_updated_at, created_at
FROM deployments;

ALTER TABLE deployments
    DROP COLUMN node_id,
    DROP COLUMN revision,
    DROP COLUMN phase,
    DROP COLUMN progress_bytes,
    DROP COLUMN total_bytes,
    DROP COLUMN status_message,
    DROP COLUMN status_revision,
    DROP COLUMN status_updated_at;
