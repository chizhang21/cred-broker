#!/usr/bin/env bash
# Test-only Helm post-renderer. Keep the Services and probes from the input
# manifest, staging the binary and loopback dependencies in the broker Pod.
set -euo pipefail
context=${1:?pass an explicit oc context}
ns=${2:?pass the temporary namespace}
fixtures=${3:?pass the lab fixtures}
[[ "$ns" =~ ^cred-broker-lab-[0-9a-f]{10}$ ]]
oc --context="$context" -n "$ns" create --dry-run=client --validate=false -f - -o json |
  jq -sr --slurpfile fixtures "$fixtures" '
    ($fixtures[] | select(.kind=="Pod").spec) as $lab |
    (.[] | select(.kind=="Deployment").spec.template.spec) |= (
      .containers[0] |= (
        .image=$lab.containers[0].image |
        .command=["sh","-c","until test -f /work/start; do sleep 1; done; exec /work/broker"] |
        .volumeMounts += [{name:"work", mountPath:"/work"}] |
        .startupProbe=(.livenessProbe + {periodSeconds:5, failureThreshold:60})
      ) |
      .containers += ($lab.containers | map(select(.name=="postgres" or .name=="bao"))) + [
        {name:"dex", image:"ghcr.io/dexidp/dex:v2.43.1", command:["dex","serve","/dex/dex.yaml"],
         securityContext:.containers[0].securityContext, volumeMounts:[{name:"dex",mountPath:"/dex",readOnly:true}]}
      ] |
      .volumes += ($lab.volumes | map(select(.emptyDir))) + [{name:"dex",secret:{secretName:"dex"}}]
    ) | ([$fixtures[] | select(.kind=="NetworkPolicy")] + .)[] | "---\n" + tojson'
