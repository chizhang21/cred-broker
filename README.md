# cred-broker

**Give agents access to tools without giving them your API keys.**

[简体中文](README.zh-CN.md) · [Quickstart](docs/getting-started.md) · [Helm](charts/cred-broker/README.md) · [Architecture](docs/design/architecture.md) · [Security](SECURITY.md)

cred-broker integrates with Agentgateway to inject personal API keys at the MCP gateway. The agent uses its Gateway Key. For each authorized tool call, the gateway adds the user's provider token to the upstream request. The token stays out of agent configuration, prompts and tool arguments.

Alice and Bob share one MCP endpoint. Each has a different Gateway Key and binds their own search account to `query`. The search service charges each account separately. When Alice rotates her token in the web UI, the next authorization check uses it without changing her agent or restarting the gateway.

## How it works

```mermaid
sequenceDiagram
    participant A as Agent
    participant G as Agentgateway
    participant B as cred-broker
    participant S as MCP server
    A->>G: tools/call + Gateway Key
    G->>G: Authenticate the key
    G->>B: Verified key ID + target + tool over mTLS
    B->>B: Check owner and binding, read credential, commit audit
    B-->>G: Set Authorization header or deny
    G->>G: Check header and tool policy
    G->>S: Authorized request with personal Bearer token
    S-->>G: Tool result
    G-->>A: Tool result
```

- **Choose an account per tool.** Bind one credential to several operations or pick different accounts for different tools. Personal tool discovery is a separate, opt-in binding for dedicated single-target backends.
- **Let users manage their own tokens.** Sign in with OIDC to add, rotate, disable or delete a credential. The management API returns metadata only.
- **Audit credential use at the gateway.** cred-broker records the authorization decision before releasing a credential. A missing binding, unreadable token or failed audit write blocks personal credential use. The gateway controls key issuance, tool access and forwarding.
- **Start with one service.** SQLite stores metadata. AES-256-GCM protects tool credentials in files. Mount the master key separately. PostgreSQL and OpenBao are independently optional.

![Selecting an account for specific tools in the Chinese-language web UI](docs/images/bindings.png)

## Install with Helm

Run these commands from the repository root with Helm 3, kubectl and a Linux amd64 cluster. The default `standalone` mode starts a single-user management UI. You can try credential management without provisioning a database, vault, storage class, gateway or identity provider.

**Before the first public image is available**, [build or choose an image](docs/getting-started.md) your nodes can pull and append `--set-string image="$IMAGE"` to the Helm command. If you downloaded the [0.1.0 preview](docs/releases/v0.1.0.md) chart, replace `./charts/cred-broker` with `./cred-broker-0.1.0.tgz`.

```sh
helm upgrade --install cred-broker ./charts/cred-broker -n broker --create-namespace --wait
kubectl -n broker exec deploy/cred-broker -c broker -- /cred-broker local-password
kubectl -n broker port-forward svc/cred-broker-management 8443:8443
```

Keep the tunnel open. Visit [https://127.0.0.1:8443](https://127.0.0.1:8443) and sign in with the password printed by the second command. The self-signed certificate and random password change on restart. Add a test credential for `search`, bind it to `query` under `local`, then rotate it. The credential version should advance to 2 and the binding should remain. This mode never sends requests to the provider.

**Need to keep data?** Add `--set persistence.enabled=true` or the [persistent values file](examples/persistent/values.yaml) on first install to use the cluster's default StorageClass. Replacing the Pod deletes data in the default `emptyDir`. Enabling a PVC later does not migrate it.

## Connect a real gateway

Use a separate `mode=integrated` installation with OIDC, TLS, a gateway client CA and a master key. Register a gateway and target, then associate each verified key ID with its owner. See the [quickstart](docs/getting-started.md), [Agentgateway example](examples/agentgateway/README.md) and [upgrade guide](charts/cred-broker/README.md#旧版升级).

### Run the end-to-end test from source

From the source tree on Linux amd64, install Go 1.27.5, Make, Bash, OpenSSL and Docker, then run the isolated end-to-end test.

```sh
make standalone
```

The test runs Agentgateway v1.7.0 and cred-broker with a test identity provider, a simulated MCP server and synthetic credentials. It checks the actual outbound header, switches credentials during a session, then revokes access. Expect `PASS`. The lab exits and cleans up. No cluster or provider account is needed.

## Check the fit

- The current adapter supports Agentgateway, Streamable HTTP and Bearer tokens for `tools/call` and optional `tools/list`. The upstream must allow initialization without a personal token and authenticate each request independently.
- The broker, gateway and upstream see the provider token. Use trusted upstreams that never echo credentials, remove conflicting authentication headers and verify injection before forwarding. Clients sharing a Gateway Key share its bindings.
- Local storage runs on one replica. Back up metadata and ciphertext together, and keep the original master key separately. See [operations](docs/operations.md) and [failure tests](docs/faults.md).

[User guide](docs/self-service.md) · [Management API](docs/api.md) · [Validation](docs/validation.md) · [Benchmarks](docs/performance.md) · [Changelog](CHANGELOG.md) · [Contributing](CONTRIBUTING.md) · [Apache-2.0](LICENSE) · [Third-party notices](THIRD_PARTY_NOTICES.txt)
