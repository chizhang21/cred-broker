# Connect Agentgateway to cred-broker

Start with Agentgateway v1.7.0 on Kubernetes, a dedicated MCP route to a search server and a separate [integrated cred-broker installation](../../docs/getting-started.md#1-prepare-the-platform--准备平台资源). This example assumes anonymous initialization and tool discovery. The search server checks a Bearer token on every `tools/call`.

| Setting | Example | Who sets it |
| --- | --- | --- |
| Gateway ID | `demo-gateway` | Platform operator |
| Gateway client certificate URI SAN | `spiffe://example.org/ns/gateways/sa/gateway` | Workload identity issuer |
| Authenticated API key metadata | `{"keyId":"k_123"}` | Trusted key issuer |
| Remote processor metadata | `backend: '"tools"'` and `keyId: apiKey.keyId` | Gateway operator |
| MCP target name | `search-server` | Gateway operator |
| Broker target ID | `search` | Platform operator |
| Operation | `query` | Upstream tool name, without the gateway prefix |

## 1. Configure the gateway

Use a Gateway named `demo-gateway`, an AgentgatewayBackend named `tools` with only `search-server`, and a Helm release named `cred-broker` in the same namespace. Keep the route private until the policies are active.

The gateway administrator issues Alice a Gateway Key. Create the [API key Secret](https://github.com/agentgateway/agentgateway/blob/v1.7.0/controller/api/v1alpha1/agentgateway/agentgateway_policy_types.go#L1426-L1459) below using your secret management process. Replace the placeholder with a fresh test value and keep it out of source control.

```yaml
apiVersion: v1
kind: Secret
metadata: {name: gateway-keys}
stringData:
  client1: '{"key":"<GATEWAY_KEY>","metadata":{"keyId":"k_123"}}'
```

Only `metadata.keyId` defines the logical ID. The Secret entry name `client1` and client-supplied headers cannot set it. Give each logical key its own ID within the gateway.

Prepare the `gateway-client` TLS Secret with a client certificate that has exactly one URI SAN. The `broker-ca` ConfigMap holds the server CA in `ca.crt`. The broker's server certificate must cover the policy's SNI, `cred-broker`. Configure cred-broker to trust the gateway client CA.

Apply the [three example policies](policies.yaml) from the repository root after checking the names and certificates. Keep tool authorization enabled and omit static backend authentication for this target.

```sh
kubectl -n cred-broker-integrated apply -f examples/agentgateway/policies.yaml
```

The inbound policy verifies the Gateway Key and removes the inbound credentials. The MCP guardrail sends the verified `apiKey.keyId` and fixed backend name to cred-broker over mTLS. A failed check or missing Bearer header blocks forwarding. See the [integration notes](../../docs/design/integrations/agentgateway.md) for discovery or migration of existing sessions.

## 2. Bootstrap a registrar

Sign in as the designated key issuer. Verify their displayed user ID against the expected OIDC identity. For SQLite, replace the example values in [provision.json](provision.json) and run this from the project root as a platform administrator.

```sh
kubectl -n cred-broker-integrated exec -i deployment/cred-broker -- /cred-broker provision < examples/agentgateway/provision.json
```

This grants the registrar authority over key ownership for this gateway. Use the [schema owner procedure](../../docs/administration.md#可选的-postgresql) with PostgreSQL.

## 3. Register and bind one key

Alice signs in and gives her Broker user ID to the registrar. The registrar verifies she owns `k_123` and makes this request in their own authenticated management session.

```http
PUT /v1/gateways/demo-gateway/keys/k_123 HTTP/1.1
Content-Type: application/json
X-Cred-Broker: 1

{"ownerId":"<Alice's verified Broker user ID>"}
```

Expect HTTP 204. Alice refreshes the UI, adds her personal provider key for `search` without the `Bearer ` prefix and binds `query` to that credential for `k_123`. Use the original name `query` even if the gateway advertises `search-server_query`.

| Lookup | Result |
| --- | --- |
| `(demo-gateway, k_123)` | Alice's cred-broker user ID |
| `(demo-gateway, k_123, search, query)` | Alice's selected search credential |

Alice configures her agent with the gateway MCP URL and `Authorization: Bearer <GATEWAY_KEY>`. Only the gateway sends `Authorization: Bearer <PERSONAL_API_KEY>` to the search server. Rotating the personal key leaves the agent configuration unchanged.

## 4. Verify the boundary

Use a test account and an innocuous read-only call. Confirm the expected account at the upstream without logging the header. Unbind the operation and repeat. The upstream should receive no second call. A different user's Gateway Key must never select Alice's token. The automated equivalent is `make standalone` with synthetic accounts and a local test upstream.
