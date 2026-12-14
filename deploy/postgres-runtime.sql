-- Run as the schema owner after init-db / migrate-discovery. Use a dedicated
-- non-owner role with USAGE on this schema and no other inherited privileges.
GRANT SELECT ON gateways, registrars, targets, discovery_targets TO cred_broker_runtime;
GRANT SELECT, INSERT (issuer, subject) ON users TO cred_broker_runtime;
GRANT SELECT, INSERT, DELETE ON sessions TO cred_broker_runtime;
GRANT SELECT, INSERT, UPDATE (active) ON gateway_keys TO cred_broker_runtime;
GRANT SELECT, INSERT, UPDATE (version, ref, status) ON credentials TO cred_broker_runtime;
GRANT SELECT, INSERT, UPDATE (credential_id), DELETE ON bindings, discovery_bindings TO cred_broker_runtime;
GRANT SELECT, INSERT, UPDATE (published, cleanup_after), DELETE ON secret_objects TO cred_broker_runtime;
GRANT INSERT ON events TO cred_broker_runtime;

-- Older OpenBao-only schemas have no storage identity table.
DO $$ BEGIN
  IF to_regclass('broker_storage') IS NOT NULL THEN
    GRANT SELECT, INSERT ON broker_storage TO cred_broker_runtime;
  END IF;
END $$;
