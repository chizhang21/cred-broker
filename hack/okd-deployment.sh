# Sourced by okd.sh inside its temporary namespace and cleanup trap.
# Stage the binary in emptyDir instead of publishing an image. Reuse the
# loopback-only PG and OpenBao fixtures, and keep both real Service objects.
lab create secret tls cred-broker-tls --cert="$work/server.crt" --key="$work/server.key"
for ca in gateway outbound; do
  lab create configmap "cred-broker-$ca-ca" --from-file="$work/ca.crt"
done
lab create secret generic cred-broker-bao --from-literal=token=invalid-lab-token
lab create secret generic cred-broker-env \
  --from-literal='DATABASE_URL=postgres://cred_broker_runtime@127.0.0.1:5432/postgres?sslmode=disable' \
  --from-literal=BAO_KV_URL=http://127.0.0.1:8200/v1/secret --from-literal=SSL_CERT_FILE=/outbound/ca.crt \
  --from-literal=OIDC_CLIENT_ID=broker --from-literal=OIDC_CLIENT_SECRET=oidc-test-client \
  --from-literal=OIDC_ISSUER=https://127.0.0.2:5556/dex --from-literal=OIDC_REDIRECT_URL=https://127.0.0.1:8443/callback
sed 's/DEX_PORT/5556/g' integration/testdata/oidc-dex.yaml > "$work/dex.yaml"
lab create secret generic dex --from-file="$work/dex.yaml" --from-file="$work/server.crt" --from-file="$work/server.key"
awk '/^---/ && ++n==2 {exit} {print}' integration/testdata/okd.yaml |
  lab create --dry-run=client --validate=false -f - -o json > "$work/fixtures"
if [[ "$mode" == helm ]]; then
  storage=(--set mode=integrated,metadata.backend=postgres,secrets.backend=openbao)
  lab_helm() {
    [[ -n "$uid" && "$(cluster get namespace "$ns" -o jsonpath='{.metadata.uid}')" == "$uid" ]] || return 1
    helm --kube-context="$context" --namespace="$ns" "$@"
  }
  # Validate the unmodified optional hook and production resources, without
  # creating a Job that would require an external database or published image.
  lab_helm template cred-broker charts/cred-broker "${storage[@]}" --set bootstrap.enabled=true,bootstrap.existingSecret=lab-owner |
    lab create --dry-run=server -f - -o name
  # The initial release needs no published image. The upgrade starts the
  # real workload with the catalog and the same lab fixtures as deployment.
  lab_helm install cred-broker charts/cred-broker "${storage[@]}" --set replicaCount=0 --wait
  lab get configmap cred-broker-catalog -o json | jq -e '(.data["tools.json"] | fromjson) == {}' >/dev/null
  checksum=$(lab get deployment cred-broker -o json | jq -er '.spec.template.metadata.annotations["checksum/catalog"]')
  lab_helm upgrade cred-broker charts/cred-broker "${storage[@]}" --set replicaCount=1 --set 'toolCatalog.t={echo,second}' \
    --post-renderer bash --post-renderer-args hack/okd-render.sh --post-renderer-args "$context" \
    --post-renderer-args "$ns" --post-renderer-args "$work/fixtures"
  lab get deployment cred-broker -o json | jq -e --arg old "$checksum" \
    '.spec.template.metadata.annotations["checksum/catalog"] | . != null and . != $old' >/dev/null
  selector=app.kubernetes.io/instance=cred-broker,app.kubernetes.io/component=broker
else
  bash hack/okd-render.sh "$context" "$ns" "$work/fixtures" < deploy/broker.yaml | lab create -f -
  selector=app=cred-broker
fi
for _ in {1..30}; do
  pod=$(lab get pods -l "$selector" -o name)
  [[ -z "$pod" ]] || break
  sleep 1
done
lab wait --for=jsonpath='{.status.phase}'=Running "$pod" --timeout=150s || { lab get events | tail -15; exit 1; }
pod_uid=$(lab get "$pod" -o jsonpath='{.metadata.uid}')
for bin in broker probe client.crt client.key; do
  lab exec -i "$pod" -c broker -- sh -c "cat > /work/$bin && chmod 700 /work/$bin" < "$work/$bin"
done
lab exec "$pod" -c postgres -- sh -c 'for i in $(seq 1 30); do pg_isready -h 127.0.0.1 -U postgres -q && exit 0; sleep 1; done; exit 1'
sql() { lab exec -i "$pod" -c postgres -- psql -X -qAt -U postgres -v ON_ERROR_STOP=1; }
sql <<<'CREATE ROLE cred_broker_runtime LOGIN;'
if [[ "$mode" == helm ]]; then
  lab exec "$pod" -c broker -- sh -c 'cat "$TOOL_CATALOG_FILE"' | jq -e '. == {"t":["echo","second"]}' >/dev/null
  lab exec "$pod" -c broker -- sh -c 'DATABASE_URL=postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable /work/broker bootstrap-db'
else
  lab exec "$pod" -c broker -- sh -c 'DATABASE_URL=postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable /work/broker init-db'
  sql < deploy/postgres-runtime.sql
fi
sql <<'SQL'
INSERT INTO gateways VALUES ('lab','spiffe://lab/gateway');
INSERT INTO targets VALUES ('t','lab','lab','private','Personal');
SQL
probe_deployment() {
  lab exec "$pod" -c broker -- sh -c "DEPLOYMENT_PHASE=$1 exec /work/probe -test.v -test.run '^TestDeployedBroker$' -test.timeout=30s"
}
lab exec "$pod" -c broker -- touch /work/start
probe_deployment before
lab exec -i "$pod" -c bao -- sh -c 'BAO_ADDR=http://127.0.0.1:8200 BAO_TOKEN=lab-only bao policy write cred-broker -' < deploy/openbao.hcl
lab exec "$pod" -c bao -- sh -c 'BAO_ADDR=http://127.0.0.1:8200 BAO_TOKEN=lab-only bao token create -ttl=10m -no-default-policy -policy=cred-broker -format=json' |
  jq -e '{stringData:{token:.auth.client_token}}' | lab patch secret cred-broker-bao --type=merge --patch-file=/dev/stdin
lab rollout status deployment/cred-broker --timeout=190s
probe_deployment after
# Provision the test gateway identity for the credential created over HTTPS.
sql <<'SQL'
INSERT INTO gateway_keys(gateway_id,key_id,owner_id) SELECT 'lab','alice',owner_id FROM credentials;
INSERT INTO bindings SELECT 'lab','alice',target_id,'echo',owner_id,id FROM credentials;
SQL
probe_deployment runtime
lab get "$pod" -o json | jq -e --arg uid "$pod_uid" \
  '.metadata.uid==$uid and all(.status.containerStatuses[]; .ready and .restartCount==0)' >/dev/null
[[ $(sql <<<"SELECT count(*) FROM events WHERE action='create' AND decision='committed' AND actor_id IS NOT NULL;") == 1 ]]
[[ $(sql <<<"SELECT count(*) FROM events WHERE action='check' AND decision='allow' AND key_id='alice';") == 1 ]]
lab logs "$pod" -c broker > "$work/log"
if grep -Eq 'fixture-|oidc-test-|invalid-lab-token|code=|id_token|access_token' "$work/log"; then
  echo "Sensitive data in broker logs" >&2
  exit 1
fi
echo 'OKD Secret rotation, unchanged Pod, zero restarts, audit and broker log checks passed'
if [[ "$mode" == helm ]]; then
  lab_helm uninstall cred-broker --wait --timeout=150s
  remaining=$(lab get deployment/cred-broker service/cred-broker service/cred-broker-management \
    configmap/cred-broker-catalog --ignore-not-found -o name)
  [[ -z "$remaining" ]]
  lab get secret/cred-broker-env secret/cred-broker-tls secret/cred-broker-bao configmap/cred-broker-gateway-ca configmap/cred-broker-outbound-ca -o name
  echo 'OKD Helm install, catalog upgrade, bootstrap-db and uninstall checks passed'
fi
