-- 0003_deployments.sql — continuous deployments and their per-device services.
--
-- A deployment is standing desired state ("this module must run on every device
-- matching this selector"), not a job: it has no completion, only a removal. It
-- fans out into one service row per matched device.
--
-- The two halves of a service row have different owners, which is why they are
-- separated below:
--   * `desired` is the control plane's intent. Only an operator changes it.
--   * every reported_* column is the agent's observation, refreshed on each
--     status report. A restart of the control plane keeps the intent and lets
--     the agents re-report the rest.

BEGIN;

CREATE TABLE deployments (
    id         TEXT PRIMARY KEY,
    module     TEXT NOT NULL,
    runtime    TEXT NOT NULL,               -- 'native' | 'python'
    args       TEXT[] NOT NULL DEFAULT '{}',
    selector   TEXT NOT NULL DEFAULT '',    -- human-readable description
    total      INTEGER NOT NULL DEFAULT 0,  -- devices matched at creation
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    removed_at TIMESTAMPTZ                  -- NULL = still in force
);

CREATE INDEX idx_deployments_created ON deployments (created_at DESC);

CREATE TABLE services (
    id            TEXT PRIMARY KEY,
    deployment_id TEXT NOT NULL REFERENCES deployments(id) ON DELETE CASCADE,
    system_id     TEXT NOT NULL REFERENCES systems(id) ON DELETE CASCADE,
    module        TEXT NOT NULL,
    runtime       TEXT NOT NULL,
    args          TEXT[] NOT NULL DEFAULT '{}',

    -- Intent (control plane owns this).
    desired       BOOLEAN NOT NULL DEFAULT true,

    -- Observation (the device's agent owns everything below).
    state          TEXT NOT NULL DEFAULT 'pending',  -- pending|running|crashed|stopped
    pid            INTEGER NOT NULL DEFAULT 0,
    restarts       INTEGER NOT NULL DEFAULT 0,
    last_exit_code INTEGER NOT NULL DEFAULT 0,
    output_tail    TEXT NOT NULL DEFAULT '',
    error          TEXT NOT NULL DEFAULT '',
    started_at     TIMESTAMPTZ,             -- when the current process started
    reported_at    TIMESTAMPTZ,             -- last status report from the agent

    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),

    -- One device runs a given deployment's module once, not many times.
    CONSTRAINT services_unique_per_device UNIQUE (deployment_id, system_id)
);

-- The agent's hot path: "what should this device be running?"
CREATE INDEX idx_services_system ON services (system_id);
-- The operator's view of one deployment's fan-out.
CREATE INDEX idx_services_deployment ON services (deployment_id);

COMMIT;
