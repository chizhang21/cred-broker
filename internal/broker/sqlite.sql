-- UUIDs are text. Timestamps are Unix seconds.
CREATE TABLE users (
    id text PRIMARY KEY,
    issuer text NOT NULL, subject text NOT NULL, active integer NOT NULL DEFAULT true,
    UNIQUE (issuer, subject)
) STRICT;
CREATE TABLE sessions (
    digest blob PRIMARY KEY, user_id text NOT NULL REFERENCES users(id),
    expires integer NOT NULL
) STRICT;
CREATE INDEX session_expiry ON sessions(expires);
CREATE TABLE gateways (
    id text PRIMARY KEY, client_uri text NOT NULL UNIQUE
) STRICT;
CREATE TABLE registrars (
    gateway_id text REFERENCES gateways(id), issuer text, subject text,
    PRIMARY KEY (gateway_id, issuer, subject)
) STRICT;
CREATE TABLE targets (
    id text PRIMARY KEY, gateway_id text NOT NULL REFERENCES gateways(id),
    backend text NOT NULL, service text NOT NULL,
    mode text NOT NULL CHECK (mode IN ('Personal','None')),
    discovery_enabled integer NOT NULL DEFAULT false CHECK (NOT discovery_enabled OR mode='Personal'),
    UNIQUE (gateway_id, backend, service),
    UNIQUE (gateway_id, id)
) STRICT;
CREATE TABLE gateway_keys (
    gateway_id text REFERENCES gateways(id), key_id text,
    owner_id text NOT NULL REFERENCES users(id), active integer NOT NULL DEFAULT true,
    PRIMARY KEY (gateway_id,key_id),
    UNIQUE (gateway_id,key_id,owner_id)
) STRICT;
-- Immutable references, including pending and abandoned writes.
CREATE TABLE secret_objects (
    ref text PRIMARY KEY, credential_id text NOT NULL,
    published integer NOT NULL DEFAULT false, cleanup_after integer,
    CHECK (published OR cleanup_after IS NOT NULL),
    UNIQUE (credential_id, ref)
) STRICT;
CREATE INDEX cleanup_queue ON secret_objects(cleanup_after) WHERE cleanup_after IS NOT NULL;
CREATE TABLE credentials (
    id text PRIMARY KEY, owner_id text NOT NULL REFERENCES users(id),
    target_id text NOT NULL REFERENCES targets(id), name text NOT NULL,
    version integer NOT NULL DEFAULT 1, ref text,
    status text NOT NULL DEFAULT 'active' CHECK (status IN ('active','disabled','deleting','destroyed')),
    CHECK ((ref IS NULL) = (status IN ('deleting','destroyed'))),
    FOREIGN KEY (id,ref) REFERENCES secret_objects(credential_id,ref),
    UNIQUE (id,owner_id,target_id)
) STRICT;
CREATE TABLE bindings (
    gateway_id text, key_id text, target_id text, operation text,
    owner_id text NOT NULL, credential_id text NOT NULL,
    PRIMARY KEY (gateway_id,key_id,target_id,operation),
    FOREIGN KEY (gateway_id,key_id,owner_id) REFERENCES gateway_keys(gateway_id,key_id,owner_id),
    FOREIGN KEY (gateway_id,target_id) REFERENCES targets(gateway_id,id),
    FOREIGN KEY (credential_id,owner_id,target_id) REFERENCES credentials(id,owner_id,target_id)
) STRICT;
CREATE TABLE events (
    time integer DEFAULT (unixepoch()), request_id text, action text NOT NULL,
    actor_id text, gateway_id text, key_id text, target_id text, operation text,
    credential_id text, decision text NOT NULL
) STRICT;

-- A page of an aggregated list can contain just one service. Check the
-- registered backend as well as the service names supplied by the gateway.
CREATE VIEW discovery_targets AS
SELECT t.id, t.gateway_id FROM targets t
WHERE t.discovery_enabled AND NOT EXISTS (
    SELECT 1 FROM targets other WHERE other.gateway_id=t.gateway_id
        AND other.backend=t.backend AND other.id<>t.id
);

CREATE TABLE discovery_bindings (
    gateway_id text, key_id text, target_id text,
    owner_id text NOT NULL, credential_id text NOT NULL,
    PRIMARY KEY (gateway_id,key_id,target_id),
    FOREIGN KEY (gateway_id,key_id,owner_id) REFERENCES gateway_keys(gateway_id,key_id,owner_id),
    FOREIGN KEY (gateway_id,target_id) REFERENCES targets(gateway_id,id),
    FOREIGN KEY (credential_id,owner_id,target_id) REFERENCES credentials(id,owner_id,target_id)
) STRICT;

CREATE TABLE broker_storage (
    singleton integer PRIMARY KEY CHECK (singleton=1),
    binding text NOT NULL
) STRICT;
