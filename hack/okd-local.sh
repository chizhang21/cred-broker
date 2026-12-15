#!/usr/bin/env bash
# Sourced from okd.sh with a disposable namespace, UID guard and cleanup trap.
# Stage the exact broker binary in UBI. No external issuer, CA or test secrets.
set -euo pipefail
[[ "$ns" =~ ^cred-broker-lab-[0-9a-f]{10}$ && -n "$uid" ]]
helm package charts/cred-broker -d "$work" >/dev/null
chart=("$work"/cred-broker-*.tgz)
echo "Testing broker $(sha256sum "$work/broker" | cut -d' ' -f1)"
awk '/^---/{exit} {print}' integration/testdata/okd.yaml | lab create -f -
# Helm's renderer uses a scratch volume to stage the test program before startup.
cat >"$work/render" <<'RENDER'
set -euo pipefail
oc --context="$1" -n "$2" create --dry-run=client --validate=false -f - -o json |
  jq -sr '
    (.[] | select(.kind=="Deployment").spec.template.spec) |= (
      .volumes += [{name:"work",emptyDir:{}}] |
      (.containers[0], .initContainers[]?) |= (
        .image="registry.access.redhat.com/ubi9/ubi-minimal:9.6" |
        .volumeMounts += [{name:"work",mountPath:"/work"}] |
        .command=["sh","-ec","until test -e /work/ready; do sleep 1; done; exec /work/broker "+(.args[0] // "")] |
        del(.args)
      ) |
      .containers[0].startupProbe=(.containers[0].livenessProbe + {periodSeconds:5, failureThreshold:60})
    ) | .[] | "---\n" + tojson'
RENDER
release() {
  [[ "$(cluster get namespace "$ns" -o jsonpath='{.metadata.uid}')" == "$uid" ]] || return 1
  helm --kube-context="$context" -n "$ns" "$@"
}
install() {
  release upgrade --install cred-broker "${chart[0]}" --post-renderer bash \
    --post-renderer-args "$work/render" --post-renderer-args "$context" --post-renderer-args "$ns" "$@"
}
pod=
verify() {
  local phase=$1 container=$2 old=$pod
  for _ in {1..75}; do
    pod=$(lab get pods -l app.kubernetes.io/instance=cred-broker -o json |
      jq -r --arg old "$old" --arg container "$container" '
        .items[] | select(.metadata.name!=$old and .metadata.deletionTimestamp==null) |
        select(any((.status.initContainerStatuses[]?,.status.containerStatuses[]?);.name==$container and .state.running)) |
        .metadata.name')
    [[ -n "$pod" ]] && break
    sleep 2
  done
  if [[ -z "$pod" ]]; then lab get events | tail -16; return 1; fi
  for file in broker probe; do
    lab exec -i "$pod" -c "$container" -- sh -ec "cat >/work/$file; chmod 700 /work/$file" <"$work/$file"
  done
  lab exec "$pod" -c "$container" -- touch /work/ready
  lab wait --for=condition=Ready "pod/$pod" --timeout=100s || {
    lab logs "$pod" -c "$container" --tail=6
    lab get events | tail -12
    return 1
  }
  lab exec "$pod" -c broker -- sh -ec "LOCAL_PHASE=$phase exec /work/probe -test.run '^TestLocalHelm$' -test.v -test.timeout=30s"
}
install
verify seed broker
[[ -z "$(lab get pvc -o name)" ]]
[[ "$(lab get svc -o name | sort)" == $'service/cred-broker\nservice/cred-broker-management' ]]
install
lab exec "$pod" -c broker -- sh -ec "LOCAL_PHASE=restore exec /work/probe -test.run '^TestLocalHelm$' -test.v -test.timeout=30s"
lab delete pod "$pod" --wait --timeout=90s
verify seed broker
install --set persistence.enabled=true
verify seed init-master
pv=$(lab get pvc cred-broker-data -o json | jq -er --arg sc "$storage_class" '
  select(.status.phase=="Bound" and .spec.storageClassName==$sc) | .spec.volumeName')
echo "StorageClass=$storage_class PV=$pv"
master_uid=$(lab get secret cred-broker-local-master -o jsonpath='{.metadata.uid}')
[[ "$(lab get secret cred-broker-local-master -o jsonpath='{.immutable}')" == true ]]
if install --dry-run=server --set persistence.enabled=true,existingSecrets.master=wrong >"$work/reject" 2>&1; then
  echo 'Expected Helm to reject changing the master Secret' >&2
  exit 1
fi
grep -q 'changing the master Secret' "$work/reject"
install --set persistence.enabled=true --set 'toolCatalog.search={query,fetch,extra}'
verify restore init-master
release uninstall cred-broker --wait --timeout=150s
[[ "$(lab get pvc cred-broker-data -o jsonpath='{.spec.volumeName}')" == "$pv" ]]
[[ "$(lab get secret cred-broker-local-master -o jsonpath='{.metadata.uid}')" == "$master_uid" ]]
install --set persistence.enabled=true,persistence.existingClaim=cred-broker-data,existingSecrets.master=cred-broker-local-master
verify restore broker
release uninstall cred-broker --wait --timeout=150s
echo 'Standalone installation, upgrade, Pod replacement and retained volume/key passed'
