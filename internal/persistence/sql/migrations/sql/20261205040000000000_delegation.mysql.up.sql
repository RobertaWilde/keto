CREATE TABLE keto_delegations
(
    id              CHAR(36)    NOT NULL PRIMARY KEY,
    nid             CHAR(36)    NOT NULL,
    delegation_key  VARCHAR(512) NOT NULL,
    namespace       VARCHAR(64) NOT NULL,
    object          VARCHAR(255) NOT NULL,
    relation        VARCHAR(64) NOT NULL,
    delegator       VARCHAR(255) NOT NULL,
    delegatee       VARCHAR(255) NOT NULL,
    effective_at    DATETIME(3) NOT NULL,
    expires_at      DATETIME(3) NOT NULL,
    status          VARCHAR(16) NOT NULL,
    version         BIGINT      NOT NULL DEFAULT 1,
    created_at      DATETIME(3) NOT NULL,
    updated_at      DATETIME(3) NOT NULL,
    revoked_at      DATETIME(3) NULL,
    revoke_reason   TEXT        NOT NULL,
    CONSTRAINT chk_keto_delegations_status CHECK (status IN ('active', 'expired', 'revoked')),
    CONSTRAINT keto_delegations_network_key_uidx UNIQUE (nid, delegation_key)
);

-- Mandated structural index: delegation - effective moment - expiry moment - status.
CREATE INDEX keto_delegations_window_idx
    ON keto_delegations (delegation_key, effective_at, expires_at, status);

-- Expiry sweep access path: due active records for a network.
CREATE INDEX keto_delegations_expiry_idx
    ON keto_delegations (nid, status, expires_at);
