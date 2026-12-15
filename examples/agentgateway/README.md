# Connect Agentgateway to cred-broker

Start with Agentgateway v1.7.0 on Kubernetes, a dedicated MCP route to a search server and the [default installation from this checkout](../../docs/getting-started.md#source-image). This example assumes anonymous initialization and tool discovery. The search server checks a Bearer token on every `tools/call`.

| Setting | Example | Who sets it |
| --- | --- | --- |
| Gateway ID | `demo-gateway` | Platform operator |
| Gateway client certificate URI SAN | `spiffe://example.org/ns/gateways/sa/gateway` | Workload identity issuer |
| Authenticated API key metadata | `{"keyId":"k_123"}` | Trusted key issuer |
| Remote processor metadata | `backend: '"tools"'` and `keyId: apiKey.keyId` | Gateway operator |
| MCP target name | `search-server` | Gateway operator |
| Broker target ID | `search-api` (local) or `search` (OIDC) | Platform operator |
| Operation | `query` | Upstream tool name, without the gateway prefix |

## 1. Configure the gateway

Use a Gateway named `demo-gateway`, an AgentgatewayBackend named `tools` with only `search-server`, and a Helm release named `cred-broker` in the same namespace, `cred-broker`. For OIDC use the release namespace throughout. Keep the route private until the policies are active.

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

For a fresh local test only, run the following from the repository root. [test-certs.sh](test-certs.sh) creates one-day certificates for the example names in a private temporary directory and removes the signing key. For an existing deployment use your workload certificates and CA bundles. Restrict access to both private keys and to writes to the trusted CA ConfigMaps.

```sh
CERTS=$(bash examples/agentgateway/test-certs.sh)
kubectl -n cred-broker create secret tls cred-broker-tls --cert="$CERTS/server.crt" --key="$CERTS/server.key"
kubectl -n cred-broker create configmap cred-broker-gateway-ca --from-file=ca.crt="$CERTS/ca.crt"
kubectl -n cred-broker create secret tls gateway-client --cert="$CERTS/client.crt" --key="$CERTS/client.key"
kubectl -n cred-broker create configmap broker-ca --from-file=ca.crt="$CERTS/ca.crt"
```

Remove the temporary private files after importing them. The default installation accepts new gateway connections once Kubernetes has projected the certificate and CA. Missing trust blocks the handshake. A healthy management endpoint alone does not establish pairing.

Apply the [three example policies](policies.yaml) after checking the names, API key Secret and certificates. Keep tool authorization enabled and omit static backend authentication for this target.

```sh
kubectl -n cred-broker apply -f examples/agentgateway/policies.yaml
```

The inbound policy verifies the Gateway Key and removes the inbound credentials. The MCP guardrail sends the verified `apiKey.keyId` and fixed backend name to cred-broker over mTLS. A failed check or missing Bearer header blocks forwarding. See the [integration notes](../../docs/design/integrations/agentgateway.md) for discovery or migration of existing sessions.

## 2. Register the key

For the default login, an operator verifies that `k_123` belongs to the local owner. Check the [registration file](provision-local.json) against the actual gateway, client URI, backend and target. Run the command below after the broker has started.

```sh
kubectl -n cred-broker exec -i deployment/cred-broker -c broker -- /cred-broker provision < examples/agentgateway/provision-local.json
```

This registers `demo-gateway / k_123` and target `search-api` atomically. Repeating the same registration is safe. Only the ID is registered. The agent keeps its Gateway Key and the user enters the personal API key in the UI. Continue to [bind the tool](#3-bind-the-tool).

### OIDC registration

For [OIDC installations](../../docs/getting-started.md#oidc), use the following steps instead of local registration. Use the existing management and gateway certificates and the OIDC namespace in step 1. The example OIDC target ID is `search`.

Sign in as the designated key issuer. Verify their displayed user ID against the expected OIDC identity. For SQLite, replace the example values in [provision.json](provision.json) and run this from the project root as a platform administrator.

```sh
kubectl -n cred-broker-integrated exec -i deployment/cred-broker -- /cred-broker provision < examples/agentgateway/provision.json
```

This grants the registrar authority over key ownership for this gateway. Use the [schema owner procedure](../../docs/administration.md#可选的-postgresql) with PostgreSQL.

Alice signs in and gives her Broker user ID to the registrar. The registrar verifies she owns `k_123` and makes this request in their own authenticated management session.

```http
PUT /v1/gateways/demo-gateway/keys/k_123 HTTP/1.1
Content-Type: application/json
X-Cred-Broker: 1

{"ownerId":"<Alice's verified Broker user ID>"}
```

Expect HTTP 204.

## 3. Bind the tool

Alice [signs in](../../docs/getting-started.md#local-login), refreshes the UI and adds her personal provider key for `search-api` (or `search` with OIDC) without the `Bearer ` prefix. She binds `query` to that credential for `k_123`. Use the original name `query` even if the gateway advertises `search-server_query`.

| Lookup | Result |
| --- | --- |
| `(demo-gateway, k_123)` | Alice's cred-broker user ID |
| `(demo-gateway, k_123, search-api, query)` | Alice's selected search credential |

Alice configures her agent with the gateway MCP URL and `Authorization: Bearer <GATEWAY_KEY>`. Only the gateway sends `Authorization: Bearer <PERSONAL_API_KEY>` to the search server. Rotating the personal key leaves the agent configuration unchanged.

## 4. Verify the boundary

Use a test account and an innocuous read-only call. Confirm the expected account at the upstream without logging the header. Unbind the operation and repeat. The upstream should receive no second call. A different user's Gateway Key must never select Alice's token. The automated equivalent is `make standalone` with synthetic accounts and a local test upstream.

## 5. Retire a key

Revoke the actual Gateway Key at the gateway. For local login the operator also disables its broker registration with the following command.

```sh
kubectl -n cred-broker exec deployment/cred-broker -c broker -- /cred-broker revoke demo-gateway k_123
```

With OIDC, the registrar uses `DELETE /v1/gateways/demo-gateway/keys/k_123`. Never reassign a revoked ID. Use a new ID and new bindings for a replacement key.
