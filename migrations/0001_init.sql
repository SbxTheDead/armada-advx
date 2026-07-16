-- 0001_init.sql — initial schema for the Armada control plane.
--
-- Design notes:
--   * The platform manages a single fleet: there is no tenant scoping. Grouping
--     is done with plain attributes (project/region/environment/provider/tags)
--     so a machine can be sliced along many axes without a rigid hierarchy.
--   * Secrets (join keys, agent API keys) are stored only as SHA-256 hashes;
--     plaintext is shown to the operator/agent exactly once.
--   * Telemetry (heartbeats) is append-only and time-partitioned in production;
--     this initial migration keeps a simple table plus a "latest" materialized
--     view pattern via a covering index.
--
-- Apply with any migration runner (golang-migrate, goose, dbmate) or psql.

BEGIN;

CREATE TABLE systems (
    id            TEXT PRIMARY KEY,
    name          TEXT NOT NULL,
    fqdn          TEXT NOT NULL UNIQUE,
    project       TEXT NOT NULL DEFAULT '',
    region        TEXT NOT NULL DEFAULT '',
    environment   TEXT NOT NULL DEFAULT '',
    provider      TEXT NOT NULL DEFAULT '',
    tags          TEXT[] NOT NULL DEFAULT '{}',
    labels        JSONB  NOT NULL DEFAULT '{}',
    arch          TEXT NOT NULL DEFAULT '',
    os            TEXT NOT NULL DEFAULT '',
    agent_version TEXT NOT NULL DEFAULT '',
    lifecycle     TEXT NOT NULL DEFAULT 'pending',
    health        TEXT NOT NULL DEFAULT 'unknown',
    last_check_in TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_systems_region ON systems (region);
CREATE INDEX idx_systems_health ON systems (health);
CREATE INDEX idx_systems_tags   ON systems USING GIN (tags);
CREATE INDEX idx_systems_labels ON systems USING GIN (labels);

CREATE TABLE agent_identities (
    system_id    TEXT PRIMARY KEY REFERENCES systems(id) ON DELETE CASCADE,
    api_key_hash TEXT NOT NULL UNIQUE,     -- sha256 hex of the bearer key
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_agent_identities_key ON agent_identities (api_key_hash);

CREATE TABLE heartbeats (
    id             BIGSERIAL PRIMARY KEY,
    system_id      TEXT NOT NULL REFERENCES systems(id) ON DELETE CASCADE,
    agent_version  TEXT NOT NULL DEFAULT '',
    uptime_seconds BIGINT NOT NULL DEFAULT 0,
    metrics        JSONB  NOT NULL DEFAULT '{}',
    problem        BOOLEAN NOT NULL DEFAULT false,
    message        TEXT NOT NULL DEFAULT '',
    sent_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Fast "latest heartbeat per system" lookups.
CREATE INDEX idx_heartbeats_system_time ON heartbeats (system_id, sent_at DESC);

CREATE TABLE inventory_snapshots (
    system_id    TEXT PRIMARY KEY REFERENCES systems(id) ON DELETE CASCADE,
    collected_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    snapshot     JSONB NOT NULL
);

COMMIT;
