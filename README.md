# cred-broker

[简体中文](README.zh-CN.md)

**Give agents access to MCP tools without giving them your API keys.**

cred-broker manages personal API keys for MCP tools. An AI gateway verifies the agent's Gateway Key and asks cred-broker which credential the caller can use for the requested service and tool. The gateway adds that credential to the upstream request.

## What problem does it solve?

Alice and Bob use the same search tool through one MCP endpoint. They have different Gateway Keys, so each can bind the tool to their own account and use their own quota.

```mermaid
flowchart LR
    A[Agent] -->|Gateway Key| G[AI Gateway]
    G -->|Personal API key| M[MCP server]
    G <-->|Credential check| B[cred-broker]
    U[User] -->|Keys and bindings| B
```

- **Choose an account per tool.** Use a work account for `query` and a personal account for `fetch`, or bind one key to both.
- **Manage your own keys.** Add, rotate, disable or delete a key in the [web UI](docs/self-service.md) without changing the agent's configuration.
- **Audit each decision.** For tools that require a personal key, a missing binding or a failed audit write blocks the call.

## Quick start

The default `standalone` mode lets one user try credential management. It does not forward tool calls or expose an API to retrieve stored keys. For live calls, go to [Gateway integration](#gateway-integration).

Use Helm 3 and kubectl with a Linux amd64 Kubernetes cluster. Built-in SQLite stores metadata and encrypted files hold the API keys. No external database or vault is required.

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

## Gateway integration

The first release supports [Agentgateway](examples/agentgateway/README.md). Follow the [setup guide](docs/getting-started.md#1-prepare-the-platform--准备平台资源) to deploy a separate `mode=integrated` instance with OIDC and mTLS. Keep the built-in storage or opt into PostgreSQL, OpenBao or both.

1. The **administrator** registers the gateway and tool service, then associates each verified Gateway Key ID with its owner.
2. Each **user** signs in, adds a provider API key and binds it to the tools they want to use.
3. Configure the **agent** with the gateway's MCP URL and its Gateway Key. Clients sharing a Gateway Key share its bindings.
