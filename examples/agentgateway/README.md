# Register a shared search service

This example maps one existing Agentgateway v1.7.0 backend to a personal credential. Use the same identifiers on both sides. The gateway, its TLS identity and OIDC client are platform resources.

| Setting | Example | Who sets it |
| --- | --- | --- |
| Gateway ID | `okd-main` | Platform operator |
| Gateway client certificate URI SAN | `spiffe://example.org/ns/gateways/sa/gateway` | Workload identity issuer |
| Authenticated API key metadata | `{"keyId":"k_123"}` | Trusted key issuer |
| Remote processor metadata | `backend: '"tools"'` and `keyId: apiKey.keyId` | Gateway operator |
| MCP target name | `search-server` | Gateway operator |
| Broker target ID | `search` | Platform operator |
| Operation | `query` | Upstream tool name, without the gateway prefix |

## 1. Configure the gateway

The [example policies](policies.yaml) assume an existing Gateway named `okd-main`, an AgentgatewayBackend named `tools` with only `search-server`, and a Broker release named `cred-broker` in the same namespace. Edit resource names and SNI to match your environment. The gateway client certificate must have exactly one URI SAN. The `broker-ca` ConfigMap trusts the Broker server certificate. The Broker uses a separate CA to verify the client identity.

Merge these settings into a **dedicated test route** first. Keep your existing tool authorization policy. Configure a trusted upstream that accepts anonymous initialization and validates a Bearer header on every call. Remove any static backend authentication for that target. The example checks calls only. Read the [integration notes](../../docs/design/integrations/agentgateway.md) before enabling personal discovery or changing a route with live sessions.

## 2. Bootstrap a registrar

Sign in as the designated key issuer. Verify their displayed user ID against the expected OIDC identity. For SQLite, replace the example values in [provision.json](provision.json) and run this from the project root as a platform administrator.

```sh
kubectl -n cred-broker-integrated exec -i deployment/cred-broker -- /cred-broker provision < examples/agentgateway/provision.json
```

This grants the registrar authority over key ownership for this gateway. Use the [schema owner procedure](../../docs/administration.md#可选的-postgresql) with PostgreSQL.

## 3. Register and bind one key

Alice signs in and gives her Broker user ID to the registrar. The registrar verifies she owns `k_123` and makes this request in their own authenticated management session.

```http
PUT /v1/gateways/okd-main/keys/k_123 HTTP/1.1
Content-Type: application/json
X-Cred-Broker: 1

{"ownerId":"<Alice's verified Broker user ID>"}
```

Expect HTTP 204. Alice refreshes the UI, adds her search provider token for `search` and binds it to `query` for `k_123`. She configures her agent with the MCP endpoint and Gateway Key. Only the key ID and owner ID go into the registration request.

## 4. Verify the boundary

Use a test account and an innocuous read-only call. Confirm the expected account at the upstream without logging the header. Unbind the operation and repeat. The upstream should receive no second call. A different user's Gateway Key must never select Alice's token. The automated equivalent is `make standalone` with synthetic accounts and a local test upstream.
