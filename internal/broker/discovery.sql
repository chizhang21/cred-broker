-- Apply once to the original schema. Existing targets remain call-only.
ALTER TABLE targets ADD COLUMN discovery_enabled boolean NOT NULL DEFAULT false
    CHECK (NOT discovery_enabled OR mode='Personal');

-- A page of an aggregated list can contain just one service. Check the
-- registered backend as well as the service names supplied by the gateway.
CREATE VIEW discovery_targets AS
SELECT t.id, t.gateway_id FROM targets t
WHERE t.discovery_enabled AND NOT EXISTS (
    SELECT FROM targets other WHERE other.gateway_id=t.gateway_id
        AND other.backend=t.backend AND other.id<>t.id
);

CREATE TABLE discovery_bindings (
    gateway_id text, key_id text, target_id text,
    owner_id uuid NOT NULL, credential_id uuid NOT NULL,
    PRIMARY KEY (gateway_id,key_id,target_id),
    FOREIGN KEY (gateway_id,key_id,owner_id) REFERENCES gateway_keys(gateway_id,key_id,owner_id),
    FOREIGN KEY (gateway_id,target_id) REFERENCES targets(gateway_id,id),
    FOREIGN KEY (credential_id,owner_id,target_id) REFERENCES credentials(id,owner_id,target_id)
);
