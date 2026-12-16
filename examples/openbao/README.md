# Use OpenBao KV v2 with SQLite

Use [these values](values.yaml) for a fresh installation that keeps its metadata in SQLite and saves personal API keys in an existing OpenBao KV v2 mount. The gateway configuration stays the same. The PVC preserves the mapping between SQLite and the external secrets.

1. Prepare a namespace named `cred-broker`. Use a dedicated KV v2 mount named `secret` or adjust the mount prefix in the [policy](../../deploy/openbao.hcl).
2. Have the OpenBao administrator issue a token with that policy. Put the token in a protected file outside the repository and set `TOKEN_FILE` to its path. Keep the token out of Helm values. Replace the example address with the HTTPS API endpoint for your mount.

```sh
kubectl -n cred-broker create secret generic cred-broker-env \
  --from-literal=BAO_KV_URL=https://bao.example.org/v1/secret
kubectl -n cred-broker create secret generic cred-broker-bao --from-file=token="$TOKEN_FILE"
helm upgrade --install cred-broker https://github.com/chizhang21/cred-broker/releases/download/v0.1.1/cred-broker-0.1.1.tgz \
  -n cred-broker \
  -f examples/openbao/values.yaml --wait
```

For a private CA, mount the [outbound CA bundle](../../charts/cred-broker/README.md#接入网关) and include `SSL_CERT_FILE=/outbound/ca.crt` in the environment Secret. Manage token renewal or replacement outside the broker. The broker reads the mounted token file on each request.

Use the same [Agentgateway registration and binding](../agentgateway/README.md) as for the encrypted file backend. To use PostgreSQL and OIDC as well, see [the external storage example](../postgres-openbao/values.yaml). Changing backends on an existing installation requires a separate migration.
