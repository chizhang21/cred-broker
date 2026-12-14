-- Bootstrap on an empty PostgreSQL database. Gateway identities, registrar
-- grants and targets are provisioned by the platform, never by a tool caller.
CREATE TABLE users (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    issuer text NOT NULL, subject text NOT NULL, active boolean NOT NULL DEFAULT true,
    UNIQUE (issuer, subject)
);
CREATE TABLE sessions (
    digest bytea PRIMARY KEY, user_id uuid NOT NULL REFERENCES users,
    expires timestamptz NOT NULL
);
CREATE INDEX session_expiry ON sessions(expires);
CREATE TABLE gateways (
    id text PRIMARY KEY, client_uri text NOT NULL UNIQUE
);
CREATE TABLE registrars (
    gateway_id text REFERENCES gateways, issuer text, subject text,
    PRIMARY KEY (gateway_id, issuer, subject)
);
CREATE TABLE targets (
    id text PRIMARY KEY, gateway_id text NOT NULL REFERENCES gateways,
    backend text NOT NULL, service text NOT NULL,
    mode text NOT NULL CHECK (mode IN ('Personal','None')),
    UNIQUE (gateway_id, backend, service),
    UNIQUE (gateway_id, id)
);
CREATE TABLE gateway_keys (
    gateway_id text REFERENCES gateways, key_id text,
    owner_id uuid NOT NULL REFERENCES users, active boolean NOT NULL DEFAULT true,
    PRIMARY KEY (gateway_id,key_id),
    UNIQUE (gateway_id,key_id,owner_id)
);
-- A new opaque path per write, always KV v2 version 1. The queue survives
-- process failure between a secret write and a PostgreSQL commit.
CREATE TABLE secret_objects (
    ref uuid PRIMARY KEY, credential_id uuid NOT NULL,
    published boolean NOT NULL DEFAULT false, cleanup_after timestamptz,
    CHECK (published OR cleanup_after IS NOT NULL),
    UNIQUE (credential_id, ref)
);
CREATE INDEX cleanup_queue ON secret_objects(cleanup_after) WHERE cleanup_after IS NOT NULL;
CREATE TABLE credentials (
    id uuid PRIMARY KEY, owner_id uuid NOT NULL REFERENCES users,
    target_id text NOT NULL REFERENCES targets, name text NOT NULL,
    version bigint NOT NULL DEFAULT 1, ref uuid,
    status text NOT NULL DEFAULT 'active' CHECK (status IN ('active','disabled','deleting','destroyed')),
    CHECK ((ref IS NULL) = (status IN ('deleting','destroyed'))),
    FOREIGN KEY (id,ref) REFERENCES secret_objects(credential_id,ref),
    UNIQUE (id,owner_id,target_id)
);
CREATE TABLE bindings (
    gateway_id text, key_id text, target_id text, operation text,
    owner_id uuid NOT NULL, credential_id uuid NOT NULL,
    PRIMARY KEY (gateway_id,key_id,target_id,operation),
    FOREIGN KEY (gateway_id,key_id,owner_id) REFERENCES gateway_keys(gateway_id,key_id,owner_id),
    FOREIGN KEY (gateway_id,target_id) REFERENCES targets(gateway_id,id),
    FOREIGN KEY (credential_id,owner_id,target_id) REFERENCES credentials(id,owner_id,target_id)
);
CREATE TABLE events (
    time timestamptz DEFAULT now(), request_id text, action text NOT NULL,
    actor_id text, gateway_id text, key_id text, target_id text, operation text,
    credential_id text, decision text NOT NULL
);

CREATE TABLE broker_storage (
 singleton integer PRIMARY KEY CHECK (singleton=1),
 binding text NOT NULL
);