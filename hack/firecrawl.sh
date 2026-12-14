#!/usr/bin/env bash
# Stdin is a single base64 Secret data field. Calls require explicit opt-in.
set -euo pipefail
usage=0
if [[ $# == 1 && $1 == --usage ]]; then
  usage=1
elif [[ $# != 0 ]]; then
  echo 'Usage: bash hack/firecrawl.sh [--usage]' >&2
  exit 2
fi
if [[ -t 0 ]]; then
  echo 'Pipe an authorized base64 Firecrawl API key on stdin.' >&2
  exit 2
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
bash hack/test-certs.sh "$work" </dev/null
CGO_ENABLED=0 go test -c -o "$work/probe" ./integration </dev/null
# agentgateway v1.7.0. No published ports, Docker logs or persistent credential files.
docker run --rm -i --read-only --tmpfs /tmp --log-driver=none --ulimit core=0 \
  --cap-drop=ALL --security-opt=no-new-privileges --user "$(id -u):$(id -g)" \
  -v "$work:/lab:ro" --entrypoint /lab/probe -e FIRECRAWL_LIVE=1 -e FIRECRAWL_USAGE="$usage" \
  cr.agentgateway.dev/agentgateway@sha256:60216aafb03d37f94e952ff3d51d2f630a65b10ecaebdc0a864882f92610c45b \
  -test.v -test.run '^TestFirecrawlCatalog$' -test.timeout=90s
