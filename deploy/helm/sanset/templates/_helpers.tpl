{{- define "sanset.name" -}}{{ .Release.Name | trunc 40 | trimSuffix "-" }}{{- end -}}

{{- define "sanset.labels" -}}
app.kubernetes.io/part-of: sanset
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version }}
{{- end -}}

{{/* selector labels: include with (dict "ctx" $ "component" "api") */}}
{{- define "sanset.selector" -}}
app.kubernetes.io/instance: {{ .ctx.Release.Name }}
app.kubernetes.io/component: {{ .component }}
{{- end -}}

{{/* image: include with (dict "ctx" $ "image" .Values.images.x) */}}
{{- define "sanset.image" -}}
{{- $tag := .image.tag | default .ctx.Chart.AppVersion -}}
{{- with .ctx.Values.global.imageRegistry -}}{{ trimSuffix "/" . }}/{{- end -}}{{ .image.repository }}:{{ $tag }}
{{- end -}}

{{- define "sanset.podSecurity" -}}
runAsNonRoot: true
runAsUser: {{ .Values.podSecurity.runAsUser }}
runAsGroup: {{ .Values.podSecurity.runAsGroup }}
fsGroup: {{ .Values.podSecurity.fsGroup }}
fsGroupChangePolicy: OnRootMismatch
seccompProfile: {type: RuntimeDefault}
{{- end -}}

{{- define "sanset.containerSecurity" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities: {drop: [ALL]}
{{- end -}}

{{- define "sanset.pullSecrets" -}}
{{- with .Values.global.imagePullSecrets }}
imagePullSecrets:
{{- range . }}
  - name: {{ . }}
{{- end }}
{{- end }}
{{- end -}}

{{/* required anti-affinity across nodes for one component */}}
{{- define "sanset.spread" -}}
affinity:
  podAntiAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      - topologyKey: kubernetes.io/hostname
        labelSelector:
          matchLabels:
            {{- include "sanset.selector" . | nindent 12 }}
{{- end -}}

{{- define "sanset.storageClass" -}}
{{- with .Values.global.storageClass }}
storageClassName: {{ . }}
{{- end }}
{{- end -}}

{{/* sanset config.yaml: in-cluster defaults, then the user's config on top. */}}
{{- define "sanset.config" -}}
{{- $n := include "sanset.name" . -}}
{{- $defaults := dict
  "collector" (dict
    "listen" ":8080"
    "vmagent_url" (printf "http://%s-vmagent:8429/api/v1/import/prometheus" $n)
    "vmauth_url" (printf "http://%s-vmauth:8427" $n)
    "kuparashit_dir" "/kuparashit"
    "topology_path" "/data/topology.db"
    "lease_name" (printf "%s-collector" $n)
    "peer_service" (printf "%s-collector-peers" $n))
  "api" (dict
    "listen" ":8081"
    "collector_url" (printf "http://%s-collector:8080" $n)
    "snapshot_dir" "/data/api"
    "vmauth_url" (printf "http://%s-vmauth:8427" $n)
    "auth" (dict "session_key_file" "/etc/sanset/session/session-key"))
  "sources" (list) -}}
{{- toYaml (mustMergeOverwrite $defaults (deepCopy .Values.config)) -}}
{{- end -}}
