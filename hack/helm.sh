#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
chart=charts/cred-broker
trap 'echo "Helm check failed at line $LINENO" >&2' ERR

helm lint --strict "$chart"
minimal=$(helm template example "$chart" -f examples/minimal/values.yaml)
grep -Fq '"search":["query","fetch"]' <<<"$minimal"
grep -Fq 'emptyDir: {}' <<<"$minimal"
legacy=$(helm template example "$chart" -f examples/postgres-openbao/values.yaml)
grep -Fq 'name: METADATA_BACKEND, value: "postgres"' <<<"$legacy"
grep -Fq 'name: SECRETS_BACKEND, value: "openbao"' <<<"$legacy"
[[ "$legacy" != *'kind: PersistentVolumeClaim'* ]]
defaults=$(helm template cred-broker "$chart")
[[ $(helm template cred-broker "$chart" -f examples/full/values.yaml) == "$defaults" ]]
[[ $(helm template cred-broker "$chart" --set mode=standalone) == "$defaults" ]]
[[ $(grep -c '^kind: ' <<<"$defaults") == 4 ]]
[[ $(grep -c '^kind: Service$' <<<"$defaults") == 2 ]]
grep -qx '  type: ClusterIP' <<<"$defaults"
grep -Fq 'name: CRED_BROKER_MODE, value: "local"' <<<"$defaults"
grep -Fq 'name: grpc, port: 9443, targetPort: runtime' <<<"$defaults"
grep -Fq 'name: GATEWAY_CA, value: /trust/ca.crt' <<<"$defaults"
grep -Fq 'secretName: "cred-broker-tls", optional: true' <<<"$defaults"
grep -Fq 'name: "cred-broker-gateway-ca", optional: true' <<<"$defaults"
[[ "$defaults" != *secretRef* && "$defaults" != *envFrom* && "$defaults" != *outbound* ]]
[[ "$defaults" != *initContainers* && "$defaults" != *serviceAccountToken* ]]
grep -qx '  name: cred-broker-management' <<<"$defaults"
[[ "$defaults" != *'kind: Job'* && "$defaults" != *'kind: Secret'* ]]
grep -Fq 'name: TOOL_CATALOG_FILE, value: /catalog/tools.json' <<<"$defaults"
grep -Fq 'name: METADATA_BACKEND, value: "sqlite"' <<<"$defaults"
grep -Fq 'name: SECRETS_BACKEND, value: "file"' <<<"$defaults"
grep -Fq 'name: DATA_DIR, value: /data' <<<"$defaults"
grep -Fq 'name: MASTER_KEY_FILE, value: /run/cred-broker/master' <<<"$defaults"
grep -Fq 'name: login, mountPath: /run/cred-broker' <<<"$defaults"
integrated=$(helm template cred-broker "$chart" --set mode=integrated)
[[ $(grep -c '^kind: Service$' <<<"$integrated") == 2 ]]
[[ $(helm template cred-broker "$chart" --set mode=oidc) == "$integrated" ]]
grep -Fq 'name: CRED_BROKER_MODE, value: "oidc"' <<<"$integrated"
grep -Fq 'secretName: "cred-broker-tls", optional: false' <<<"$integrated"
grep -Fq 'name: "cred-broker-gateway-ca", optional: false' <<<"$integrated"
grep -Fq 'name: MASTER_KEY_FILE, value: /keys/master' <<<"$integrated"
grep -Fq 'secretName: "cred-broker-master"' <<<"$integrated"
grep -Fq 'key: master, path: master' <<<"$integrated"
grep -Fq 'name: master, mountPath: /keys, readOnly: true' <<<"$integrated"
grep -Fq 'name: GATEWAY_CA, value: /trust/ca.crt' <<<"$integrated"
[[ "$integrated" != *local-master* && "$integrated" != *'/run/cred-broker'* ]]
grep -Fq 'strategy: {type: Recreate}' <<<"$defaults"
grep -Fq 'fsGroup: 65532' <<<"$defaults"
grep -Fq 'name: data, mountPath: /data' <<<"$defaults"
grep -A1 '^ *- name: data$' <<<"$defaults" | grep -Fq 'emptyDir: {}'
[[ "$defaults" != *BAO_TOKEN_FILE* && "$defaults" != *cred-broker-bao* ]]
[[ "$defaults" != *PersistentVolumeClaim* && "$defaults" != *persistentVolumeClaim* && "$defaults" != *storageClassName* ]]
grep -Fq 'scheme: HTTPS, port: management, path: /readyz' <<<"$defaults"
grep -Fq 'scheme: HTTPS, port: management, path: /livez' <<<"$defaults"

persistent=$(helm template cred-broker "$chart" -f examples/persistent/values.yaml)
[[ $(grep -c '^kind: PersistentVolumeClaim$' <<<"$persistent") == 1 ]]
grep -Fq 'helm.sh/resource-policy: keep' <<<"$persistent"
grep -Fq 'claimName: "cred-broker-data"' <<<"$persistent"
grep -Fq 'storage: "1Gi"' <<<"$persistent"
[[ "$persistent" != *storageClassName* && "$persistent" != *'emptyDir: {}'* ]]
grep -Fq 'resourceNames: ["cred-broker-local-master"]' <<<"$persistent"
grep -Fq 'verbs: ["get", "patch"]' <<<"$persistent"
grep -Fq 'args: [init-master]' <<<"$persistent"
[[ $(grep -c 'mountPath: /var/run/secrets/kubernetes.io/serviceaccount' <<<"$persistent") == 1 ]]
[[ $(grep -c '^kind: Secret$' <<<"$persistent") == 1 ]]
existing=$(helm template demo "$chart" --set persistence.enabled=true,persistence.existingClaim=data,existingSecrets.master=my-key)
grep -Fq 'claimName: "data"' <<<"$existing"
grep -Fq 'secretName: "my-key"' <<<"$existing"
[[ "$existing" != *initContainers* && "$existing" != *'kind: Secret'* && "$existing" != *'kind: PersistentVolumeClaim'* ]]
[[ $(helm template cred-broker "$chart" --set persistence.enabled=true --set-string persistence.storageClass=) == "$persistent" ]]
[[ $(helm template cred-broker "$chart" --set persistence.enabled=true,persistence.storageClass=null) == "$persistent" ]]

sqlite_bao=$(helm template demo "$chart" --set mode=integrated,secrets.backend=openbao,persistence.enabled=true,persistence.storageClass=fast,persistence.size=3Gi \
  --api-versions security.openshift.io/v1)
grep -Fq 'name: METADATA_BACKEND, value: "sqlite"' <<<"$sqlite_bao"
grep -Fq 'name: SECRETS_BACKEND, value: "openbao"' <<<"$sqlite_bao"
grep -Fq 'name: BAO_TOKEN_FILE, value: /bao/token' <<<"$sqlite_bao"
grep -Fq 'storageClassName: "fast"' <<<"$sqlite_bao"
grep -Fq 'storage: "3Gi"' <<<"$sqlite_bao"
[[ "$sqlite_bao" != *master* && "$sqlite_bao" != *fsGroup* ]]

local_bao=$(helm template demo "$chart" -f examples/openbao/values.yaml)
grep -Fq 'name: CRED_BROKER_MODE, value: "local"' <<<"$local_bao"
grep -Fq 'name: METADATA_BACKEND, value: "sqlite"' <<<"$local_bao"
grep -Fq 'name: BAO_TOKEN_FILE, value: /bao/token' <<<"$local_bao"
grep -Fq 'secretRef: {name: "cred-broker-env"}' <<<"$local_bao"
grep -Fq 'kind: PersistentVolumeClaim' <<<"$local_bao"
[[ "$local_bao" != *master* && "$local_bao" != *initContainers* && "$local_bao" != *storageClassName* ]]

pg_okd=$(helm template demo "$chart" -f examples/postgres-file/values.yaml --api-versions security.openshift.io/v1)
grep -Fq 'name: METADATA_BACKEND, value: "postgres"' <<<"$pg_okd"
grep -Fq 'name: SECRETS_BACKEND, value: "file"' <<<"$pg_okd"
grep -Fq 'kind: PersistentVolumeClaim' <<<"$pg_okd"
[[ "$pg_okd" != *storageClassName* && "$pg_okd" != *fsGroup:* && "$pg_okd" != *BAO_TOKEN_FILE* ]]

pg_file_args=(--set mode=integrated,metadata.backend=postgres,existingSecrets.master=my-master \
  --set persistence.enabled=true,persistence.existingClaim=my-claim,persistence.fsGroup=1234 \
  --set bootstrap.enabled=true,bootstrap.existingSecret=owner)
pg_file=$(helm template demo "$chart" "${pg_file_args[@]}")
grep -Fq 'claimName: "my-claim"' <<<"$pg_file"
grep -Fq 'secretName: "my-master"' <<<"$pg_file"
grep -Fq 'fsGroup: 1234' <<<"$pg_file"
grep -Fq 'kind: Job' <<<"$pg_file"
[[ "$pg_file" != *BAO_TOKEN_FILE* && "$pg_file" != *'kind: PersistentVolumeClaim'* && "$pg_file" != *emptyDir* ]]
pg_job=$(helm template demo "$chart" "${pg_file_args[@]}" --show-only templates/bootstrap.yaml)
[[ "$pg_job" != *master* && "$pg_job" != *my-claim* && "$pg_job" != *envFrom* ]]

external=(--set mode=integrated,metadata.backend=postgres,secrets.backend=openbao)
external_only=$(helm template demo "$chart" "${external[@]}" --set persistence.enabled=true)
[[ "$external_only" != *PersistentVolumeClaim* && "$external_only" != *DATA_DIR* && "$external_only" != *emptyDir* ]]
custom=(
  "${external[@]}"
  --set replicaCount=2
  --set image=example.invalid/broker:test
  --set existingSecrets.env=runtime-env,existingSecrets.tls=server-tls,existingSecrets.bao=bao-file
  --set existingConfigMaps.gatewayCA=client-ca,existingConfigMaps.outboundCA=outbound-ca
  --set bootstrap.enabled=true,bootstrap.existingSecret=db-owner
)
catalog='{"search":["query","fetch"]}'
install=$(helm template demo "$chart" "${custom[@]}" -f - <<<"toolCatalog: $catalog")
grep -Fxq "    $catalog" <<<"$install"
checksum=$(printf %s "$catalog" | sha256sum)
grep -Fq "checksum/catalog: \"${checksum%% *}\"" <<<"$install"
[[ "$defaults" != *"${checksum%% *}"* ]]
grep -Fq 'replicas: 2' <<<"$install"
grep -Fq 'name: BAO_TOKEN_FILE, value: /bao/token' <<<"$install"
[[ "$install" != *master* && "$install" != *Recreate* && "$install" != *DATA_DIR* && "$install" != *PersistentVolumeClaim* ]]
[[ $(grep -c 'app.kubernetes.io/component: broker$' <<<"$install") == 4 ]]
[[ $(grep -c 'image: "example.invalid/broker:test"$' <<<"$install") == 2 ]]
[[ $(grep -c 'automountServiceAccountToken: false$' <<<"$install") == 2 ]]
[[ $(grep -c 'readOnlyRootFilesystem: true$' <<<"$install") == 2 ]]

job=$(helm template demo "$chart" "${custom[@]}" --show-only templates/bootstrap.yaml)
grep -qx '    helm.sh/hook: pre-install' <<<"$job"
grep -qx '    helm.sh/hook-delete-policy: hook-succeeded,hook-failed' <<<"$job"
grep -Fq 'args: [bootstrap-db]' <<<"$job"
grep -Fq 'name: "db-owner"' <<<"$job"
grep -Fq 'key: DATABASE_URL' <<<"$job"
grep -Fq 'name: "outbound-ca"' <<<"$job"
[[ "$job" != *envFrom* && "$job" != *runtime-env* && "$job" != *bao-file* && "$job" != *server-tls* ]]
runtime=$(helm template demo "$chart" "${custom[@]}" --no-hooks)
[[ "$runtime" != *db-owner* ]]

upgrade=$(helm template demo "$chart" "${custom[@]}" --is-upgrade)
[[ "$upgrade" != *'kind: Job'* && "$upgrade" != *db-owner* && "$upgrade" != *'kind: Secret'* ]]
for name in runtime-env server-tls bao-file client-ca outbound-ca; do
  grep -Fq "\"$name\"" <<<"$upgrade"
done
grep -qx '  name: demo-management' <<<"$upgrade"
selectors=$(grep -A 4 '^  selector:$' <<<"$upgrade")
[[ $(grep -c 'app.kubernetes.io/instance: "demo"$' <<<"$selectors") == 3 ]]

reject_values() {
  if helm template demo "$chart" "$@" >/dev/null 2>&1; then
    echo "Unexpectedly accepted $*" >&2
    exit 1
  fi
}
reject_values --set bootstrap.enabled=true
reject_values --set bootstrap.enabled=true,bootstrap.existingSecret=db-owner
reject_values "${external[@]}" --set bootstrap.enabled=true
reject_values "${external[@]}" --set bootstrap.enabled=true,bootstrap.existingSecret=cred-broker-env
reject_values "${pg_file_args[@]}" --set bootstrap.existingSecret=my-master
reject_values --set existingSecrets.master=cred-broker-env
reject_values --set mode=unknown
reject_values --set secrets.backend=openbao
reject_values --set metadata.backend=postgres,secrets.backend=openbao
reject_values --set mode=integrated,metadata.backend=postgres
reject_values --set mode=integrated,secrets.backend=openbao
reject_values --set metadata.backend=unknown
reject_values --set secrets.backend=unknown
reject_values --set secrets.masterKey=never-in-values
reject_values --set persistence.existingClaim=forgot-to-enable
reject_values --set-string persistence.enabled=false
reject_values --set persistence.enabled=true,persistence.storageClass=bad_name
reject_values --set replicaCount=2
reject_values --set mode=integrated,secrets.backend=openbao,persistence.enabled=true,replicaCount=2
reject_values --set mode=integrated,metadata.backend=postgres,persistence.enabled=true,replicaCount=2
reject_values --is-upgrade "${custom[@]}" --set existingSecrets.env=db-owner
reject_values --set BAO_TOKEN=invalid
reject_values --set toolCatalog.search=invalid
long=$(printf '名%.0s' {1..86})
reject_values --set "toolCatalog.search={$long}"
reject_values --set "toolCatalog.$long={fetch}"
reject_values --set 'toolCatalog.search={query,query}'

# Package a disposable copy. Local configuration and key files must stay out.
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp -R "$chart" "$work/check"
chart="$work/check"
touch "$chart"/{.env.local,private.pem,master,broker-values.yaml}
helm package "$chart" -d "$work" >/dev/null
package=("$work"/cred-broker-*.tgz)
files=$(tar -tzf "${package[0]}")
[[ "$files" != *.env.local* && "$files" != *private.pem* && "$files" != */master* && "$files" != *broker-values.yaml* ]]
[[ $(helm template cred-broker "${package[0]}") == "$defaults" ]]
[[ $(helm template cred-broker "${package[0]}" --set persistence.enabled=true) == "$persistent" ]]

# Feed the upgrade guard old Deployment snapshots without contacting a cluster.
cat >"$chart/templates/check.yaml" <<'EOF'
{{- include "cred-broker.checkUpgrade" (dict "root" . "previous" (.Files.Get "previous.json" | fromJson)) -}}
EOF
echo '{"spec":{"template":{"spec":{"containers":[{"name":"broker","env":[{"name":"BAO_TOKEN_FILE","value":"/bao/token"}]}]}}}}' >"$chart/previous.json"
reject_values --is-upgrade
helm template demo "$chart" --is-upgrade "${external[@]}" >/dev/null
echo '{"spec":{"template":{"spec":{"containers":[{"name":"broker","env":[{"name":"METADATA_BACKEND","value":"sqlite"},{"name":"SECRETS_BACKEND","value":"file"}]}],"volumes":[{"name":"data","persistentVolumeClaim":{"claimName":"demo-data"}}]}}}}' >"$chart/previous.json"
reject_values --is-upgrade --set mode=integrated
reject_values --is-upgrade --set persistence.enabled=true
helm template demo "$chart" --is-upgrade --set mode=integrated,persistence.enabled=true >/dev/null
reject_values --is-upgrade "${external[@]}"
reject_values --is-upgrade --set mode=integrated,persistence.enabled=true,persistence.existingClaim=other
sed -i 's/"persistentVolumeClaim":{"claimName":"demo-data"}/"emptyDir":{}/' "$chart/previous.json"
helm template demo "$chart" --is-upgrade --set mode=integrated >/dev/null
sed -i 's/"env":\[/"env":[{"name":"CRED_BROKER_MODE","value":"standalone"},/' "$chart/previous.json"
reject_values --is-upgrade --set mode=integrated
helm template demo "$chart" --is-upgrade >/dev/null
helm template demo "$chart" --is-upgrade --set persistence.enabled=true >/dev/null
echo '{"spec":{"template":{"spec":{"containers":[{"name":"broker","env":[{"name":"CRED_BROKER_MODE","value":"standalone"},{"name":"METADATA_BACKEND","value":"sqlite"},{"name":"SECRETS_BACKEND","value":"file"}]}],"volumes":[{"name":"data","persistentVolumeClaim":{"claimName":"demo-data"}},{"name":"master","secret":{"secretName":"my-key"}}]}}}}' >"$chart/previous.json"
reject_values --is-upgrade --set persistence.enabled=true
helm template demo "$chart" --is-upgrade --set persistence.enabled=true,existingSecrets.master=my-key >/dev/null
sed -i 's/"volumes":/"initContainers":[{"name":"init-master","env":[{"name":"MASTER_SECRET_NAME","value":"demo-local-master"}]}],"volumes":/;s/"secret":{"secretName":"my-key"}/"emptyDir":{}/' "$chart/previous.json"
helm template demo "$chart" --is-upgrade --set persistence.enabled=true >/dev/null
reject_values --is-upgrade --set persistence.enabled=true,existingSecrets.master=my-key
echo "Helm package, emptyDir, PVC, four storage combinations, upgrade, catalog and Secret checks passed"
