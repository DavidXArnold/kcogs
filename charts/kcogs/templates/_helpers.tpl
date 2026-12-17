{{/* Chart name, overridable. */}}
{{- define "kcogs.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* Full name: the release name, plus the chart name unless the release name already contains it. */}}
{{- define "kcogs.fullname" -}}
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

{{- define "kcogs.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{- define "kcogs.labels" -}}
helm.sh/chart: {{ include "kcogs.chart" . }}
{{ include "kcogs.selectorLabels" . }}
app.kubernetes.io/version: {{ .Values.image.tag | default .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{- define "kcogs.selectorLabels" -}}
app.kubernetes.io/name: {{ include "kcogs.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{- define "kcogs.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "kcogs.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
ClusterRoles are cluster-scoped, so their name includes the namespace to keep
releases in different namespaces apart, unless it would only repeat the name.
*/}}
{{- define "kcogs.clusterRoleName" -}}
{{- $fullname := include "kcogs.fullname" . }}
{{- if eq .Release.Namespace $fullname }}
{{- $fullname }}
{{- else }}
{{- printf "%s-%s" .Release.Namespace $fullname | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}

{{/* The Secret holding the aggregated API's serving certificate. */}}
{{- define "kcogs.apiTLSSecretName" -}}
{{- printf "%s-api-tls" (include "kcogs.fullname" .) | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* The DNS names kube-apiserver uses to reach the Service. */}}
{{- define "kcogs.serviceDNSNames" -}}
{{- $svc := include "kcogs.fullname" . -}}
{{- list $svc (printf "%s.%s" $svc .Release.Namespace) (printf "%s.%s.svc" $svc .Release.Namespace) (printf "%s.%s.svc.cluster.local" $svc .Release.Namespace) | toJson }}
{{- end }}
