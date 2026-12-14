#!/usr/bin/env bash
# Sourced only from okd.sh with a fresh namespace and its UID cleanup trap.
# The Helm post-renderer adds a test-only binary staging area and loopback Dex.
# Both Services, the data volume and all Secret mounts come from the chart.
set -euo pipefail
[[ "$ns" =~ ^cred-broker-lab-[0-9a-f]{10}$ && -n "$uid" ]]
lab create secret tls cred-broker-tls --cert="$work/server.crt" --key="$work/server.key"
for ca in gateway outbound; do
  lab create configmap "cred-broker-$ca-ca" --from-file="$work/ca.crt"
done
openssl rand 32 | lab create secret generic cred-broker-master --from-file=master=/dev/stdin
lab create secret generic cred-broker-env --from-literal=SSL_CERT_FILE=/outbound/ca.crt \
  --from-literal=OIDC_CLIENT_ID=broker --from-literal=OIDC_CLIENT_SECRET=oidc-test-client \
  --from-literal=OIDC_ISSUER=https://127.0.0.2:5556/dex --from-literal=OIDC_REDIRECT_URL=https://127.0.0.1:8443/callback
sed 's/DEX_PORT/5556/g' integration/testdata/oidc-dex.yaml >"$work/dex.yaml"
lab create secret generic dex --from-file="$work/dex.yaml" --from-file="$work/server.crt" --from-file="$work/server.key"

# Reuse the isolated lab policy and UBI helper, excluding all external storage.
awk '/^---/ && ++n==2 {exit} {print}' integration/testdata/okd.yaml |
  lab create --dry-run=client --validate=false -f - -o json |
  jq 'if .kind=="Pod" then .spec.containers |= map(select(.name=="probe")) |
      .spec.volumes |= map(select(.name=="work")) else . end' >"$work/fixtures"
lab_helm() {
  [[ "$(cluster get namespace "$ns" -o jsonpath='{.metadata.uid}')" == "$uid" ]] || return 1
  helm --kube-context="$context" -n "$ns" "$@"
}
render=(--set mode=integrated --post-renderer bash --post-renderer-args hack/okd-render.sh --post-renderer-args "$context"
  --post-renderer-args "$ns" --post-renderer-args "$work/fixtures")
selector=app.kubernetes.io/instance=cred-broker,app.kubernetes.io/component=broker
claim=
pod_uid=
stage() {
  local name=$1 container=$2 filename=$3
  lab exec -i "$name" -c "$container" -- sh -c "cat > /work/$filename && chmod 700 /work/$filename" <"$work/$filename"
}
verify_pod() {
  local phase=$1 previous=$pod_uid
  for _ in {1..70}; do
    pod=$(lab get pods -l "$selector" -o json | jq -r --arg old "$previous" '
      .items[] | select(.metadata.deletionTimestamp==null and .metadata.uid!=$old and .status.phase=="Running") | .metadata.name')
    [[ -n "$pod" ]] && break
    sleep 2
  done
  if [[ -z "$pod" ]]; then lab get events | tail -16; return 1; fi
  lab get pod "$pod" -o json >"$work/pod.json"
  pod_uid=$(jq -er '.metadata.uid' "$work/pod.json")
  jq -e --arg claim "$claim" '
    .spec as $s | ($s.containers | map(.name) | sort)==["broker","dex"] and
    any($s.volumes[]; .name=="data" and
      (if $claim=="" then has("emptyDir") else .persistentVolumeClaim.claimName==$claim end)) and
    ($s.containers[0].securityContext.runAsUser>0) and
    ([$s.containers[0].env[]|select(.name=="METADATA_BACKEND" or .name=="SECRETS_BACKEND")|.value] | sort)==["file","sqlite"]
  ' "$work/pod.json" >/dev/null
  jq -r '"pod UID=\(.metadata.uid) SCC=\(.metadata.annotations["openshift.io/scc"]) runtime UID=\(.spec.containers[0].securityContext.runAsUser)"' "$work/pod.json"
  if [[ -z "$claim" ]]; then
    [[ -z "$(lab get pvc -o name)" ]]
    lab exec "$pod" -c broker -- sh -ec 'test ! -e /data/metadata && test ! -e /data/secrets'
  fi
  for file in broker probe client.crt client.key; do stage "$pod" broker "$file"; done
  lab exec "$pod" -c broker -- touch /work/start
  lab wait --for=condition=Ready "pod/$pod" --timeout=100s || {
    lab logs "$pod" -c broker --tail=6
    lab get events |tail -12
    return 1
  }
  lab exec "$pod" -c broker -- sh -c "PERSISTENCE_PHASE=$phase exec /work/probe -test.run '^TestPersistentBroker$' -test.v -test.timeout=45s"
  lab logs "$pod" -c broker >"$work/log"
  if grep -Eq 'fixture-|oidc-test-|code=|id_token|access_token' "$work/log"; then
    echo "Unexpected credential in test logs" >&2
    return 1
  fi
}

echo "Candidate binary $(sha256sum "$work/broker" | cut -d' ' -f1)"
helm package charts/cred-broker -d "$work" >/dev/null
chart=("$work"/cred-broker-*.tgz)
lab_helm install cred-broker "${chart[0]}" "${render[@]}"
verify_pod seed
lab delete pod "$pod" --wait --timeout=100s
verify_pod seed
echo "Default emptyDir starts fresh on Pod replacement without a PVC"

claim=cred-broker-data
render+=(--set persistence.enabled=true)
lab_helm upgrade cred-broker "${chart[0]}" "${render[@]}"
verify_pod seed
pv=$(lab get pvc "$claim" -o json | jq -er --arg sc "$storage_class" '
  select(.status.phase=="Bound" and .spec.storageClassName==$sc) | .spec.volumeName')
echo "StorageClass=$storage_class PV=$pv"
lab delete pod "$pod" --wait --timeout=100s
verify_pod verify
lab_helm upgrade cred-broker "${chart[0]}" --set 'toolCatalog.t={echo,second}' "${render[@]}"
verify_pod verify
lab_helm uninstall cred-broker --wait --timeout=150s
[[ "$(lab get pvc "$claim" -o jsonpath='{.spec.volumeName}')" == "$pv" ]]
lab_helm install cred-broker "${chart[0]}" --set persistence.existingClaim="$claim" "${render[@]}"
verify_pod verify
lab_helm uninstall cred-broker --wait --timeout=150s

# Clean shutdown, separate volume, no master key in the copy helper.
lab get pvc "$claim" -o json | jq '{
  apiVersion:"v1",kind:"PersistentVolumeClaim",metadata:{name:"restored"},
  spec:{storageClassName:.spec.storageClassName,accessModes:.spec.accessModes,resources:.spec.resources}
}' | lab create -f -
jq 'select(.kind=="Pod") | .metadata.name="copy" |
    .spec.containers[0].env=[] |
    .spec.containers[0].volumeMounts=[
      {name:"work",mountPath:"/work"},{name:"source",mountPath:"/source",readOnly:true},
      {name:"restore",mountPath:"/restore"}] |
    .spec.volumes += [
      {name:"source",persistentVolumeClaim:{claimName:"cred-broker-data",readOnly:true}},
      {name:"restore",persistentVolumeClaim:{claimName:"restored"}}]' "$work/fixtures" | lab create -f -
lab wait --for=condition=Ready pod/copy --timeout=150s || { lab get events | tail -12; exit 1; }
stage copy probe probe
lab exec copy -- sh -c "PERSISTENCE_PHASE=restore exec /work/probe -test.run '^TestRestoreVolume$' -test.v -test.timeout=45s"
lab delete pod copy --wait --timeout=100s
claim=restored
restored_pv=$(lab get pvc "$claim" -o jsonpath='{.spec.volumeName}')
[[ -n "$restored_pv" && "$restored_pv" != "$pv" ]]
echo "Restored PV=$restored_pv"
lab_helm install cred-broker "${chart[0]}" --set persistence.existingClaim="$claim" "${render[@]}"
verify_pod verify
lab_helm uninstall cred-broker --wait --timeout=150s
lab get pvc -o custom-columns=NAME:.metadata.name,STATUS:.status.phase,PV:.spec.volumeName
echo "SQLite and encrypted file persistence passed through replacement, upgrade, reinstall and cold restore"
