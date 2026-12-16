# Changelog

## [0.1.1](https://github.com/chizhang21/cred-broker/releases/tag/v0.1.1) (2026-12-16)

- Connect a gateway to the default single-user installation without an OIDC provider. The gateway verifies the Gateway Key and requests a personal credential for each tool call over mTLS.
- Register a gateway, target and key ID for the local owner with `provision`. Use `revoke` to retire a key ID. The local owner can manage personal keys and bindings in the UI.
- Add examples for [PostgreSQL with encrypted files on OKD](examples/postgres-file/README.md) and [SQLite with OpenBao](examples/openbao/README.md).

Keep your login method, storage backends, PVC and master key when upgrading. The old demo key is retired. See the [upgrade notes](docs/releases/v0.1.1.md#upgrading-from-v010) before replacing the Pod.

## [0.1.0](https://github.com/chizhang21/cred-broker/releases/tag/v0.1.0) (2026-12-16)

First stable release. The image and release assets are identical to the December 14 preview. Existing v0.1.0 installations need no upgrade. See the [release notes](docs/releases/v0.1.0.md) for installation and verification.

### Features

- Inject personal Bearer credentials at the MCP gateway so agents only need their Gateway Key. Select the credential by verified key ID, target and operation. Support independent personal discovery on dedicated single-target backends.
- Manage credentials through an OIDC web UI and HTTP API with batch binding, versioned rotation, disablement, revocation and retriable deletion.
- Run one Broker replica with SQLite and an encrypted file store by default. Select PostgreSQL or OpenBao independently. Keep the master key on a separate read-only mount.
- Start the single-user management UI with one Helm command. The default `standalone` mode generates a local password, TLS certificate and encryption key. Use a separate `mode=integrated` release for OIDC and gateway mTLS.
- Helm now defaults to ephemeral `emptyDir` storage. Enable `persistence.enabled=true` on first install to keep local data across Pod replacements. New PVCs use the cluster default StorageClass unless one is specified.
- Include a Helm chart, local end-to-end tests, persistent volume recovery checks, and an Agentgateway v1.7.0 policy example.
- Commit concurrent SQLite authorization audits together while requiring successful persistence before returning a credential.
- Return HTTP 503 from `/readyz` when the SQLite file is read-only or its volume reports no available blocks. Liveness stays independent of storage.

### Upgrading an existing installation

Deployments that already use OIDC must retain `mode=integrated`. The single-user and OIDC modes use separate databases. Mixed local and external storage requires persistence.

For deployments with a PVC, set `persistence.enabled=true` and keep the original claim. Enabling persistence on an ephemeral installation does not copy its local data.

Keep the original metadata and secret backends. For earlier PostgreSQL and OpenBao installations, set `metadata.backend=postgres` and `secrets.backend=openbao` explicitly and retain the original mount and credentials. Back up both stores first. See the [upgrade guide](charts/cred-broker/README.md#旧版升级). No automatic storage migration is performed.
