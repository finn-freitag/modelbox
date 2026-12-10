-- modelbox dashboard schema v1.
-- Roles are text validated in Go (extensible without migrations).
-- Secrets (sessions, API keys, enrollment tokens) are stored only as sha256 hex.

CREATE TABLE users (
    id            uuid PRIMARY KEY,
    email         text NOT NULL,
    name          text NOT NULL DEFAULT '',
    password_hash text NOT NULL,
    role          text NOT NULL,
    disabled      boolean NOT NULL DEFAULT false,
    must_change_password boolean NOT NULL DEFAULT false,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    last_login_at timestamptz
);
CREATE UNIQUE INDEX users_email_lower_idx ON users (lower(email));

CREATE TABLE sessions (
    token_hash   text PRIMARY KEY,
    user_id      uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at   timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    ip           text NOT NULL DEFAULT '',
    user_agent   text NOT NULL DEFAULT ''
);
CREATE INDEX sessions_user_idx ON sessions (user_id);

CREATE TABLE api_keys (
    id                    uuid PRIMARY KEY,
    user_id               uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name                  text NOT NULL,
    prefix                text NOT NULL,
    key_hash              text NOT NULL UNIQUE,
    scopes                text[] NOT NULL,
    all_models            boolean NOT NULL DEFAULT false,
    deployment_ids        uuid[] NOT NULL DEFAULT '{}',
    expires_at            timestamptz,
    rate_limit_per_minute integer,
    last_used_at          timestamptz,
    created_at            timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX api_keys_user_idx ON api_keys (user_id);

CREATE TABLE nodes (
    id              uuid PRIMARY KEY,
    name            text NOT NULL,
    hostname        text NOT NULL DEFAULT '',
    advertise_url   text NOT NULL DEFAULT '',
    agent_version   text NOT NULL DEFAULT '',
    -- current certificate serial (lowercase hex); NULL = revoked
    cert_serial     text,
    cert_not_after  timestamptz,
    -- previous serial, accepted for inference shortly after a renewal only
    prev_cert_serial text,
    renewed_at      timestamptz,
    hardware        jsonb NOT NULL DEFAULT '{}',
    drivers         jsonb NOT NULL DEFAULT '[]',
    ceilings        jsonb NOT NULL DEFAULT '{}',
    limits          jsonb NOT NULL DEFAULT '{}',
    usage           jsonb NOT NULL DEFAULT '{}',
    loaded_models   jsonb NOT NULL DEFAULT '[]',
    revision        bigint NOT NULL DEFAULT 0,
    connected_at    timestamptz,
    last_seen_at    timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE enroll_tokens (
    id              uuid PRIMARY KEY,
    token_hash      text NOT NULL UNIQUE,
    name            text NOT NULL DEFAULT '',
    node_id         uuid REFERENCES nodes (id) ON DELETE CASCADE,
    created_by      uuid REFERENCES users (id) ON DELETE SET NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    expires_at      timestamptz NOT NULL,
    used_at         timestamptz,
    used_by_node_id uuid,
    bootstrap       boolean NOT NULL DEFAULT false
);

CREATE TABLE deployments (
    id                uuid PRIMARY KEY,
    slug              text NOT NULL UNIQUE,
    name              text NOT NULL,
    node_id           uuid NOT NULL REFERENCES nodes (id) ON DELETE CASCADE,
    driver            text NOT NULL,
    template_id       text,
    template          jsonb NOT NULL,
    defaults          jsonb NOT NULL DEFAULT '{}',
    limits            jsonb NOT NULL DEFAULT '{}',
    available_to_all  boolean NOT NULL DEFAULT false,
    created_by        uuid REFERENCES users (id) ON DELETE SET NULL,
    revision          bigint NOT NULL DEFAULT 0,
    deleting          boolean NOT NULL DEFAULT false,
    phase             text NOT NULL DEFAULT 'pending',
    progress_bytes    bigint NOT NULL DEFAULT 0,
    total_bytes       bigint NOT NULL DEFAULT 0,
    status_message    text NOT NULL DEFAULT '',
    status_revision   bigint NOT NULL DEFAULT 0,
    status_updated_at timestamptz NOT NULL DEFAULT now(),
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX deployments_node_idx ON deployments (node_id);

CREATE TABLE deployment_grants (
    deployment_id uuid NOT NULL REFERENCES deployments (id) ON DELETE CASCADE,
    user_id       uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    PRIMARY KEY (deployment_id, user_id)
);
CREATE INDEX deployment_grants_user_idx ON deployment_grants (user_id);

CREATE TABLE audit_log (
    id          bigserial PRIMARY KEY,
    at          timestamptz NOT NULL DEFAULT now(),
    actor_id    uuid,
    actor_email text NOT NULL DEFAULT '',
    action      text NOT NULL,
    target_type text NOT NULL DEFAULT '',
    target_id   text NOT NULL DEFAULT '',
    ip          text NOT NULL DEFAULT '',
    detail      jsonb NOT NULL DEFAULT '{}'
);
CREATE INDEX audit_log_action_idx ON audit_log (action text_pattern_ops);

-- Inference usage aggregated per hour. api_key_id is the nil UUID for
-- session-authenticated calls (web UI playground). No foreign keys: history
-- survives deletion of keys, users and deployments.
CREATE TABLE usage_hourly (
    hour              timestamptz NOT NULL,
    api_key_id        uuid NOT NULL,
    deployment_id     uuid NOT NULL,
    user_id           uuid NOT NULL,
    slug              text NOT NULL,
    requests          bigint NOT NULL DEFAULT 0,
    errors            bigint NOT NULL DEFAULT 0,
    prompt_tokens     bigint NOT NULL DEFAULT 0,
    completion_tokens bigint NOT NULL DEFAULT 0,
    latency_ms_sum    bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (hour, api_key_id, deployment_id)
);
CREATE INDEX usage_hourly_user_idx ON usage_hourly (user_id, hour);

CREATE TABLE settings (
    id   integer PRIMARY KEY CHECK (id = 1),
    data jsonb NOT NULL
);
