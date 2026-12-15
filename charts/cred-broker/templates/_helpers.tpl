{{/* Leave room for -management and keep Service names valid for all Helm release names. */}}
{{- define "cred-broker.name" -}}
{{- if and (regexMatch "^[a-z][a-z0-9-]{0,51}$" .Release.Name) (not (hasSuffix "-management" .Release.Name)) -}}
{{- .Release.Name -}}
{{- else -}}
{{- printf "cb-%s" (sha256sum .Release.Name | trunc 16) -}}
{{- end -}}
{{- end -}}

{{- define "cred-broker.labels" -}}
app.kubernetes.io/name: cred-broker
app.kubernetes.io/instance: {{ .Release.Name | quote }}
{{- end -}}

{{- define "cred-broker.selector" -}}
{{ include "cred-broker.labels" . }}
app.kubernetes.io/component: broker
{{- end -}}

{{- define "cred-broker.claim" -}}
{{- default (printf "%s-data" (include "cred-broker.name" .)) .Values.persistence.existingClaim -}}
{{- end -}}

{{/* Older releases called the two login methods standalone and integrated. */}}
{{- define "cred-broker.mode" -}}
{{- if eq . "standalone" -}}local{{- else if eq . "integrated" -}}oidc{{- else -}}{{ . }}{{- end -}}
{{- end -}}

{{/* The original chart had no backend env vars and always used PostgreSQL and OpenBao. */}}
{{- define "cred-broker.checkUpgrade" -}}
{{- $old := .previous.spec.template.spec -}}
{{- $mode := "integrated" -}}
{{- $metadata := "postgres" -}}
{{- $secrets := "openbao" -}}
{{- range $old.containers }}
  {{- if eq .name "broker" }}
    {{- range .env }}
      {{- if eq .name "CRED_BROKER_MODE" }}{{ $mode = .value }}{{ end -}}
      {{- if eq .name "METADATA_BACKEND" }}{{ $metadata = .value }}{{ end -}}
      {{- if eq .name "SECRETS_BACKEND" }}{{ $secrets = .value }}{{ end -}}
    {{- end }}
  {{- end }}
{{- end }}
{{- $mode = include "cred-broker.mode" $mode }}
{{- if ne $mode (include "cred-broker.mode" .root.Values.mode) }}
  {{- fail (printf "identity mode changes require a separate installation. Retain --set mode=%s" $mode) }}
{{- end }}
{{- if or (ne $metadata .root.Values.metadata.backend) (ne $secrets .root.Values.secrets.backend) }}
  {{- fail (printf "storage backend change requires a separate migration. Retain --set metadata.backend=%s,secrets.backend=%s" $metadata $secrets) }}
{{- end }}
{{- $previousMaster := "" -}}
{{- range $old.initContainers }}
  {{- if eq .name "init-master" }}
    {{- range .env }}
      {{- if eq .name "MASTER_SECRET_NAME" }}{{ $previousMaster = .value }}{{ end -}}
    {{- end }}
  {{- end }}
{{- end }}
{{- $previousPVC := false -}}
{{- range $old.volumes }}
  {{- if and (eq .name "master") .secret }}
    {{- $previousMaster = .secret.secretName -}}
  {{- end }}
  {{- if and (eq .name "data") .persistentVolumeClaim }}
    {{- $previousPVC = true -}}
    {{- if not $.root.Values.persistence.enabled }}
      {{- fail "the existing deployment uses a PVC. Retain persistence.enabled=true and the original claim" }}
    {{- end }}
    {{- if ne .persistentVolumeClaim.claimName (include "cred-broker.claim" $.root) }}
      {{- fail "changing the data PVC requires a separate migration" }}
    {{- end }}
  {{- end }}
{{- end }}
{{- if and $previousPVC $previousMaster }}
  {{- $default := "cred-broker-master" -}}
  {{- if eq $mode "local" }}
    {{- $default = printf "%s-local-master" (include "cred-broker.name" .root) -}}
  {{- end }}
  {{- if ne $previousMaster (default $default .root.Values.existingSecrets.master) }}
    {{- fail (printf "changing the master Secret requires a separate migration. Retain existingSecrets.master=%s" $previousMaster) }}
  {{- end }}
{{- end }}
{{- end -}}

{{- define "cred-broker.podSecurity" -}}
automountServiceAccountToken: false
securityContext:
  runAsNonRoot: true
  seccompProfile: {type: RuntimeDefault}
{{- end -}}

{{- define "cred-broker.container" -}}
image: {{ .Values.image | quote }}
imagePullPolicy: {{ .Values.imagePullPolicy }}
securityContext:
  allowPrivilegeEscalation: false
  capabilities: {drop: [ALL]}
  readOnlyRootFilesystem: true
{{- end -}}
