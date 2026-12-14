#!/usr/bin/env bash
set -euo pipefail
context=${1:?pass an explicit oc context}
mode=${2:-gateway}
case "$mode" in
  gateway|deployment|helm|persistent|local) ;;
  *) echo 'Usage: bash hack/okd.sh <context> [deployment|helm|persistent|local]' >&2; exit 2 ;;
esac
work=$(mktemp -d)
ns="cred-broker-lab-$(openssl rand -hex 5)"
cluster() { oc --context="$context" "$@"; }
lab() { cluster -n "$ns" "$@"; }
cleanup() {
  rm -rf "$work"
  if [[ -n "${uid:-}" && "$(cluster get namespace "$ns" -o jsonpath='{.metadata.uid}')" == "$uid" ]]; then
    cluster delete namespace "$ns" --wait=true --timeout=150s
  fi
}
trap cleanup EXIT
if [[ "$mode" != local ]]; then bash hack/test-certs.sh "$work" "$ns"; fi
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -buildvcs=false -trimpath -o "$work/broker" ./cmd/cred-broker
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -c -ldflags="-s -w" -o "$work/probe" ./integration
if [[ "$mode" == persistent || "$mode" == local ]]; then
  # Test only dynamic scratch volumes that will be reclaimed on namespace deletion.
  storage_class=$(cluster get storageclasses -o json | jq -er '
    [.items[] | select(.metadata.annotations["storageclass.kubernetes.io/is-default-class"]=="true")] |
    select(length==1 and .[0].reclaimPolicy=="Delete") | .[0].metadata.name') ||
    { echo "This disposable test needs a default StorageClass with Delete reclaim policy." >&2; exit 1; }
fi
uid=$(cluster create namespace "$ns" -o jsonpath='{.metadata.uid}')
echo "Testing in $ns"
if [[ "$mode" == persistent || "$mode" == local ]]; then
  source "hack/okd-$mode.sh"
  exit 0
fi
if [[ "$mode" != helm ]]; then
  lab create --dry-run=server -f deploy/broker.yaml -o name
fi
if [[ "$mode" == deployment || "$mode" == helm ]]; then
  source hack/okd-deployment.sh
  exit 0
fi
lab create secret generic server --from-file=deploy/openbao.hcl --from-file=deploy/postgres-runtime.sql --from-file="$work/server.crt" --from-file="$work/server.key" --from-file="$work/ca.crt"
lab create secret tls gateway-client --cert="$work/client.crt" --key="$work/client.key"
lab create configmap test-ca --from-file="$work/ca.crt"
range=$(cluster get namespace "$ns" -o 'jsonpath={.metadata.annotations.openshift\.io/sa\.scc\.uid-range}')
[[ "$range" =~ ^[0-9]+/[0-9]+$ ]]
sed "s/LAB_NAMESPACE/$ns/g;s/LAB_UID/${range%/*}/g" integration/testdata/okd.yaml | lab create -f -
lab wait --for=condition=Ready pod/probe --timeout=150s || {
  lab get events | tail -15
  lab get pod probe -o 'custom-columns=CONTAINERS:.status.containerStatuses[*].name,PROBLEM:.status.containerStatuses[*].state.waiting.reason'
  lab logs probe -c postgres --tail=10
  lab logs probe -c bao --tail=10 | grep -i error || true
  exit 1
}
lab wait --for=condition=Programmed gateway/lab --timeout=120s || { lab get events | tail -15; exit 1; }
lab rollout status deployment/lab --timeout=110s || { lab get events | tail -15; exit 1; }
lab get pods -o 'custom-columns=NAME:.metadata.name,IMAGE:.spec.containers[*].image,READY:.status.containerStatuses[*].ready'
lab get agentgatewaypolicy -o 'custom-columns=NAME:.metadata.name,CONDITIONS:.status.ancestors[*].conditions[*].reason'
lab exec -i probe -c probe -- sh -c 'cat > /work/broker && chmod 700 /work/broker' < "$work/broker"
lab exec -i probe -c probe -- sh -c 'cat > /work/probe && chmod 700 /work/probe' < "$work/probe"
lab exec probe -c probe -- /work/probe -test.v -test.timeout=100s || {
  lab get agentgatewaypolicy -o json | jq '[.items[].status.ancestors[]?.conditions[]? | select(.status!="True")]'
  lab logs deployment/lab --tail=18 --pod-running-timeout=5s
  exit 1
}
check_gateway_log() {
  lab logs deployment/lab > "$work/log"
  if grep -qE 'fixture-|test-gw-|private-token|legacy-static' "$work/log"; then
    echo "Test credential found in gateway logs" >&2
    exit 1
  fi
}
check_gateway_log

# All changes below are scoped to the freshly created lab. The mock upstream
# must observe the static override before checking hot reload and replacement.
lab create secret generic legacy --from-literal=Authorization=legacy-static
lab patch agentgatewaybackend firecrawl-only --type=json -p \
  '[{"op":"add","path":"/spec/mcp/targets/0/static/policies/auth","value":{"secretRef":{"name":"legacy"}}}]'
gateway_pod() {
  lab get pods -o json | jq -er '[.items[] | select(.metadata.name | startswith("lab-"))]
    | if length == 1 and .[0].status.containerStatuses[0].ready
      then .[0].metadata | .name + " " + .uid
      else error("expected one ready lab gateway") end'
}
before=$(gateway_pod)
lab exec probe -c probe -- sh -c 'OKD_CUTOVER=1 exec /work/probe -test.v -test.run "^TestOKDCutover$" -test.timeout=280s' |
while IFS= read -r line; do
  printf '%s\n' "$line"
  case "$line" in
    cutover:remove-static)
      lab patch agentgatewaybackend firecrawl-only --type=json -p \
        '[{"op":"remove","path":"/spec/mcp/targets/0/static/policies/auth"}]'
      lab exec probe -c probe -- touch /work/remove-static
      ;;
    cutover:restart)
      [[ $(gateway_pod) == "$before" ]]
      check_gateway_log
      lab rollout restart deployment/lab
      lab rollout status deployment/lab --timeout=100s
      # The rollout can finish while the previous Pod is still terminating.
      lab wait --for=delete "pod/${before%% *}" --timeout=55s
      after=$(gateway_pod)
      [[ ${after#* } != "${before#* }" ]]
      printf 'Gateway replacement verified: %s -> %s\n' "${before%% *}" "${after%% *}"
      lab exec probe -c probe -- touch /work/restart
      ;;
  esac </dev/null
done
check_gateway_log
