#!/usr/bin/env bash
set -euo pipefail
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
bash hack/test-certs.sh "$work"
cp integration/testdata/gateway.yaml "$work/"
CGO_ENABLED=0 go test -c -o "$work/probe" ./integration
docker run --rm --network=none --read-only --tmpfs /tmp --cap-drop=ALL --security-opt=no-new-privileges \
  --user "$(id -u):$(id -g)" -v "$work:/lab:ro" --entrypoint /lab/probe \
  -e GATEWAY_POC=1 -e GATEWAY_BIN=/app/agentgateway cr.agentgateway.dev/agentgateway:v1.7.0 -test.v -test.run '^Test(Gateway|DiscoveryFanout)$' -test.timeout=45s
