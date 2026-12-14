#!/usr/bin/env bash
# Offline packaging only. A release passes the digest returned by GHCR.
set -euo pipefail
cd "$(dirname "$0")/.."
if (( $# < 3 || $# > 5 )); then
  echo "Usage: bash hack/package.sh VERSION GITHUB_OWNER sha256:DIGEST [OUTPUT_DIR [SBOM_FILE]]" >&2
  exit 2
fi
version=$1
owner=${2,,}
digest=$3
out=${4:-dist}
chart=charts/cred-broker
if [[ ! "$version" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] ||
   ! grep -Fxq "version: $version" "$chart/Chart.yaml" ||
   ! grep -Fxq "appVersion: \"$version\"" "$chart/Chart.yaml"; then
  echo "Expected X.Y.Z matching the chart version and appVersion" >&2
  exit 2
fi
if [[ ! "$owner" =~ ^[a-z0-9]([a-z0-9-]{0,37}[a-z0-9])?$ || ! "$digest" =~ ^sha256:[a-f0-9]{64}$ ]]; then
  echo "Invalid GitHub owner or image digest" >&2
  exit 2
fi

repo="ghcr.io/$owner/cred-broker"
image="$repo@$digest"
archive="cred-broker-$version.tgz"
files=("$archive")
if (( $# == 5 )); then
  jq -e --arg repo "$repo" --arg version "$version" '
    .bomFormat == "CycloneDX" and .metadata.component.type == "container" and
    .metadata.component.name == $repo and .metadata.component.version == $version and
    (.components | type == "array" and length > 0)
  ' "$5" >/dev/null
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
stage="$work/cred-broker"
mkdir -p "$stage" "$out"
cp -R "$chart"/{Chart.yaml,values.yaml,values.schema.json,README.md,.helmignore,templates} "$stage/"
cp LICENSE "$stage/"
sed -i "s|^image: .*|image: $image|" "$stage/values.yaml"
sed -i "s|^IMAGE=.*|IMAGE=$image|" "$stage/README.md"
helm lint --strict "$stage"
helm package "$stage" --destination "$work"
helm template cred-broker "$work/$archive" >"$work/install.yaml"
grep -Fq "image: \"$image\"" "$work/install.yaml"
cp "$work/$archive" "$out/"
if (( $# == 5 )); then
  sbom="cred-broker-$version.cdx.json"
  cp "$5" "$out/$sbom"
  files+=("$sbom")
fi
(cd "$out" && sha256sum "${files[@]}" >SHA256SUMS && sha256sum --check SHA256SUMS)
