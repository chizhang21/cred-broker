# cred-broker

[简体中文](README.zh-CN.md)

**Give agents access to MCP tools without giving them your API keys.**

cred-broker manages personal API keys for MCP tools. An AI gateway verifies the agent's Gateway Key and asks cred-broker which credential the caller can use for the requested service and tool. The gateway adds that credential to the upstream request.

## What problem does it solve?

Alice and Bob use the same search tool through one MCP endpoint. They have different Gateway Keys, so each can bind the tool to their own account and use their own quota.

```mermaid
flowchart LR
    A[Agent] -->|① Gateway Key| G[AI Gateway]
    G -->|④ Personal API key| M[MCP server]
    G -->|② keyId, target, tool| B[cred-broker]
    B -->|③ Auth header or denial| G
    U[User] -.->|Bind keys in advance| B
```

- **Choose an account per tool.** Use a work account for `query` and a personal account for `fetch`, or bind one key to both.
- **Manage your own keys.** Add, rotate, disable or delete a key in the [web UI](docs/self-service.md) without changing the agent's configuration.
- **Audit each decision.** For tools that require a personal key, a missing binding or a failed audit write blocks the call.

## Quick start

The default `standalone` mode lets one user try credential management. It does not forward tool calls or expose an API to retrieve stored keys. For live calls, see [Integrate with Agentgateway](#integrate-with-agentgateway).

Install [v0.1.0](https://github.com/chizhang21/cred-broker/releases/tag/v0.1.0) with Helm 3 and kubectl on a Linux amd64 Kubernetes cluster. Built-in SQLite stores metadata and encrypted files hold the API keys. No external database or vault is required.

```sh
helm upgrade --install cred-broker https://github.com/chizhang21/cred-broker/releases/download/v0.1.0/cred-broker-0.1.0.tgz \
  -n cred-broker --create-namespace --wait
```

By default, replacing the Pod clears local data. To keep it, add `--set persistence.enabled=true` on first install.

Print the login password, then keep the port forward running.

```sh
kubectl -n cred-broker exec deploy/cred-broker -c broker -- /cred-broker local-password
kubectl -n cred-broker port-forward svc/cred-broker-management 8443:8443
```

Open [https://127.0.0.1:8443](https://127.0.0.1:8443) and sign in with the printed password. The UI uses a self-signed certificate. Add a test key for `search`, select `local` and bind `query` to the key. Rotate it and check that the version advances to 2 while the binding stays in place.

## Integrate with Agentgateway

The [Agentgateway v1.7.0 example](examples/agentgateway/README.md) uses a single MCP search server on Kubernetes. [Install cred-broker separately in `mode=integrated`](docs/getting-started.md#1-prepare-the-platform--准备平台资源) with OIDC for user sign-in and mTLS for gateway checks.

1. **Issue a Gateway Key.** The gateway administrator gives Alice a Gateway Key and sets `metadata.keyId` in the `gateway-keys` Secret. The non-secret ID `k_123` identifies this key within the gateway. It cannot authenticate a request.

   ```yaml
   stringData:
     client1: '{"key":"<GATEWAY_KEY>","metadata":{"keyId":"k_123"}}'
   ```

2. **Connect the gateway.** Apply the [Agentgateway policies](examples/agentgateway/policies.yaml) and [register the gateway and target](examples/agentgateway/README.md#2-bootstrap-a-registrar). The inbound policy verifies and removes the Gateway Key. On each `tools/call`, the MCP guardrail sends the verified `apiKey.keyId` to cred-broker.
3. **Register the owner.** Alice signs in and shares her cred-broker user ID with the issuer. The issuer calls [`PUT /v1/gateways/demo-gateway/keys/k_123`](examples/agentgateway/README.md#3-register-and-bind-one-key) with `{"ownerId":"<userId>"}`. Neither key is sent.
4. **Bind the tool.** Alice saves her provider API key for `search` in the [web UI](docs/self-service.md). She selects `demo-gateway`, `k_123` and the tool `query`, then binds it to that credential. Agents sharing a Gateway Key share its bindings.

Give the agent only the gateway's MCP URL and Gateway Key. For an authorized call, each side receives a different key.

```text
Agent        → Agentgateway   Authorization: Bearer <GATEWAY_KEY>
Agentgateway → MCP server     Authorization: Bearer <PERSONAL_API_KEY>
```

Call `query` and confirm the server uses Alice's test account. Unbind `query` and retry. The gateway should reject the call before it reaches the server.
