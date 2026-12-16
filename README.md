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

## Install

Install [v0.1.1](https://github.com/chizhang21/cred-broker/releases/tag/v0.1.1) with Helm 3 on a Kubernetes cluster with Linux amd64 nodes. The default uses a local login, SQLite and encrypted files. No external database, vault or identity provider is required.

```sh
helm upgrade --install cred-broker https://github.com/chizhang21/cred-broker/releases/download/v0.1.1/cred-broker-0.1.1.tgz \
  -n cred-broker --create-namespace --wait
```

See [the complete values example](examples/full/values.yaml) for all settings. By default, replacing the Pod clears local data. [Enable persistence](charts/cred-broker/README.md#开启持久化) before saving credentials you want to keep.

## Integrate with Agentgateway

The [Agentgateway v1.7.0 walkthrough](examples/agentgateway/README.md) connects an existing MCP search service to the installation above. The gateway authenticates the agent and forwards tool calls. cred-broker selects the personal key for each call.

1. **Issue the Gateway Key.** Give Alice a Gateway Key and set a unique `metadata.keyId` in the gateway's Secret. The ID `k_123` identifies the key within this gateway. It cannot authenticate a request.

   ```yaml
   stringData:
     client1: '{"key":"<GATEWAY_KEY>","metadata":{"keyId":"k_123"}}'
   ```

2. **Connect the gateway.** [Configure mTLS and apply the policies](examples/agentgateway/README.md#1-configure-the-gateway). Agentgateway verifies the Gateway Key, strips it from the request and sends the verified `apiKey.keyId` to cred-broker on each `tools/call`.
3. **Register the owner.** The operator [registers the gateway, target and key ID](examples/agentgateway/README.md#2-register-the-key) for the local owner. For [multiple users with OIDC](docs/getting-started.md#oidc), the issuer associates each key ID with its owner's user ID. Registration needs neither secret.
4. **Bind the tool.** Alice [signs in](docs/getting-started.md#local-login), saves her provider API key for `search-api` and binds `demo-gateway / k_123 / query` to it. Agents sharing the same Gateway Key share its bindings.

Give the agent only the gateway's MCP URL and Gateway Key. For an authorized call, each side receives a different key.

```text
Agent        → Agentgateway   Authorization: Bearer <GATEWAY_KEY>
Agentgateway → MCP server     Authorization: Bearer <PERSONAL_API_KEY>
```

Call `query` and confirm the server uses Alice's test account. Unbind `query` and retry. The gateway should reject the call before it reaches the server.
