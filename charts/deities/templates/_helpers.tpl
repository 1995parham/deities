{{/*
Expand the name of the chart.
*/}}
{{- define "deities.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "deities.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "deities.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "deities.labels" -}}
helm.sh/chart: {{ include "deities.chart" . }}
{{ include "deities.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "deities.selectorLabels" -}}
app.kubernetes.io/name: {{ include "deities.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "deities.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "deities.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Create the name of the role to use
*/}}
{{- define "deities.roleName" -}}
{{- include "deities.fullname" . }}
{{- end }}

{{/*
Create the name of the role binding to use
*/}}
{{- define "deities.roleBindingName" -}}
{{- include "deities.fullname" . }}
{{- end }}

{{/*
Process config to replace auth secretRef with environment variable placeholders
*/}}
{{- define "deities.processedConfig" -}}
{{- $config := deepCopy .Values.config -}}
{{- if and $config.controller $config.controller.registries -}}
  {{- range $idx, $registry := $config.controller.registries -}}
    {{- if and $registry.auth $registry.auth.secretRef -}}
      {{- $_ := unset $registry.auth "secretRef" -}}
      {{- $_ := set $registry.auth "username" (printf "${DEITIES_REGISTRY_%d_USERNAME}" $idx) -}}
      {{- $_ := set $registry.auth "password" (printf "${DEITIES_REGISTRY_%d_PASSWORD}" $idx) -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- if not $config.server.address -}}
  {{- $_ := set $config.server "address" (printf ":%d" (int .Values.service.port)) -}}
{{- end -}}
{{- if .Values.webhook.tokenSecretRef.name -}}
  {{- $_ := set $config.server "webhook_token" "${DEITIES_WEBHOOK_TOKEN}" -}}
{{- end -}}
{{- if and (not .Values.rbac.clusterWide) (not $config.controller.discovery.namespaces) -}}
  {{- $_ := set $config.controller.discovery "namespaces" (list .Release.Namespace) -}}
{{- end -}}
{{- if eq $config.state.backend "configmap" -}}
  {{- if not $config.state.namespace -}}
    {{- $_ := set $config.state "namespace" .Release.Namespace -}}
  {{- end -}}
  {{- if not $config.state.name -}}
    {{- $_ := set $config.state "name" (printf "%s-state" (include "deities.fullname" .)) -}}
  {{- end -}}
{{- end -}}
{{- $config | toYaml -}}
{{- end -}}

{{/*
The permissions Deities needs. Reading workloads and patching their pod template
is the whole of it; pods are read to see which image each one runs. Pull secrets
are only readable when rbac.readPullSecrets is set.
*/}}
{{- define "deities.rbacRules" -}}
- apiGroups: ["apps"]
  resources: ["deployments", "statefulsets", "daemonsets"]
  verbs: ["get", "list", "update"]
- apiGroups: [""]
  resources: ["pods"]
  verbs: ["get", "list"]
{{- if .Values.rbac.readPullSecrets }}
- apiGroups: [""]
  resources: ["secrets"]
  verbs: ["get"]
{{- end }}
{{- end -}}
