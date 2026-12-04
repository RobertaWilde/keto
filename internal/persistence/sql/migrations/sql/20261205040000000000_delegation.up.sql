-- Time-bounded delegations. The window index is the mandated
-- (delegation, effective_at, expires_at, status) composite index.
CREATE TABLE keto_delegations
(
    id              UUID        NOT NULL PRIMARY KEY,
    nid             UUID        NOT NULL,
    delegation_key  TEXT        NOT NULL,
    namespace       TEXT        NOT NULL,
    object          TEXT        NOT NULL,
    relation        TEXT        NOT NULL,
    delegator       TEXT        NOT NULL,
    delegatee       TEXT        NOT NULL,
    effective_at    TIMESTAMP   NOT NULL,
    expires_at      TIMESTAMP   NOT NULL,
    status          VARCHAR(16) NOT NULL,
    version         BIGINT      NOT NULL DEFAULT 1,
    created_at      TIMESTAMP   NOT NULL,
    updated_at      TIMESTAMP   NOT NULL,
    revoked_at      TIMESTAMP   NULL,
    revoke_reason   TEXT        NOT NULL DEFAULT '',
    CONSTRAINT chk_keto_delegations_status CHECK (status IN ('active', 'expired', 'revoked'))
);

-- One mutable window aggregate per network + relational delegation identity.
CREATE UNIQUE INDEX keto_delegations_network_key_uidx
    ON keto_delegations (nid, delegation_key);

-- Mandated structural index: delegation - effective moment - expiry moment - status.
CREATE INDEX keto_delegations_window_idx
    ON keto_delegations (delegation_key, effective_at, expires_at, status);

-- Expiry sweep access path: due active records for a network.
CREATE INDEX keto_delegations_expiry_idx
    ON keto_delegations (nid, status, expires_at);
