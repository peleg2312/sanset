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

{{/* where the API and the gap checker read metrics: vmauth, or an external VictoriaMetrics */}}
{{- define "sanset.readURL" -}}
{{- $x := .Values.victoriametrics.external -}}
{{- if $x.enabled -}}
{{- if contains "/api/v1" ($x.readURL | default "") }}{{ fail (printf "victoriametrics.external.readURL %q: the query API base only, without /api/v1 (cluster: http://vmselect:8481/select/0/prometheus)" $x.readURL) }}{{ end -}}
{{- required "victoriametrics.external.readURL is required when external.enabled" $x.readURL | trimSuffix "/" -}}
{{- else -}}
http://{{ include "sanset.name" . }}-vmauth:8427
{{- end -}}
{{- end -}}

{{/* "true" when the chart's vmauth asks every reader to sign in (vmauth.auth.enabled), else "" */}}
{{- define "sanset.vmauthAuth" -}}
{{- if and (not .Values.victoriametrics.external.enabled) ((.Values.vmauth.auth | default dict).enabled) }}true{{ end -}}
{{- end -}}

{{/* the Secret with grafana-password and sanset-token for vmauth */}}
{{- define "sanset.vmauthSecret" -}}
{{- (.Values.vmauth.auth | default dict).existingSecret | default (printf "%s-vmauth-auth" (include "sanset.name" .)) -}}
{{- end -}}

{{/* the generated Secret's data as it is in the cluster now ("" before the first install, or with helm template) */}}
{{- define "sanset.vmauthSecretData" -}}
{{- if not (.Values.vmauth.auth | default dict).existingSecret -}}
{{- $old := lookup "v1" "Secret" .Release.Namespace (include "sanset.vmauthSecret" .) -}}
{{- (($old | default dict).data | default dict) | toJson | sha256sum -}}
{{- end -}}
{{- end -}}

{{/* vmauth's read-only routes, the same for Grafana and SANset: what Grafana's
     Prometheus data source and SANset ask for, nothing else (no export,
     import, write, admin, status pages but buildinfo). */}}
{{- define "sanset.vmauthRoutes" -}}
{{- $n := include "sanset.name" . -}}
url_map:
  - src_paths:
      - /api/v1/query
      - /api/v1/query_range
      - /api/v1/query_exemplars
      - /api/v1/series
      - /api/v1/labels
      - /api/v1/label/[^/]+/values
      - /api/v1/metadata
      - /api/v1/status/buildinfo
    url_prefix:
      {{- range $i := until (int .Values.victoriametrics.replicas) }}
      - http://{{ $n }}-vm-{{ $i }}.{{ $n }}-vm:8428/
      {{- end }}
    load_balancing_policy: first_available
    retry_status_codes: [500, 502, 503, 504]
  # One route per replica: SANset's own reads use /replica/<i>/... when replica 0
  # stopped taking writes (disk below minFreeDiskSpace: read-only, still
  # "healthy", stale). Grafana keeps the route above; the SansetMetricsBehind
  # alert says when a replica is behind.
  {{- range $i := until (int .Values.victoriametrics.replicas) }}
  - src_paths:
      - /replica/{{ $i }}/api/v1/query
      - /replica/{{ $i }}/api/v1/query_range
    drop_src_path_prefix_parts: 2
    url_prefix: http://{{ $n }}-vm-{{ $i }}.{{ $n }}-vm:8428/
  {{- end }}
{{- end -}}

{{/* where SANset's api and collector find their vmauth token */}}
{{- define "sanset.vmauthTokenMount" -}}
{{- if include "sanset.vmauthAuth" . }}
- {name: vmauth-token, mountPath: /etc/sanset/vmauth, readOnly: true}
{{- end }}
{{- end -}}
{{- define "sanset.vmauthTokenVolume" -}}
{{- if include "sanset.vmauthAuth" . }}
# SANset's own vmauth token; read on every query, so a new one applies at once.
# Optional so a missing Secret never blocks the UI (metrics then answer 401).
- name: vmauth-token
  secret:
    secretName: {{ include "sanset.vmauthSecret" . }}
    defaultMode: 0440
    optional: true
    items: [{key: sanset-token, path: sanset-token}]
{{- end }}
{{- end -}}

{{/* read credentials for an external VictoriaMetrics (config "metrics" block) */}}
{{- define "sanset.metricsRead" -}}
{{- $x := .Values.victoriametrics.external -}}
{{- $m := dict -}}
{{- if $x.enabled -}}
{{- with $x.username }}{{ $_ := set $m "username" . }}{{ end -}}
{{- with $x.passwordKey }}{{ $_ := set $m "password_file" (printf "/etc/sanset/secrets/%s" .) }}{{ end -}}
{{- with $x.bearerTokenKey }}{{ $_ := set $m "bearer_token_file" (printf "/etc/sanset/secrets/%s" .) }}{{ end -}}
{{- if $x.insecureSkipVerify }}{{ $_ := set $m "insecure_skip_verify" true }}{{ end -}}
{{- with $x.caFile }}{{ $_ := set $m "ca_file" (printf "/etc/sanset/ca/%s" .) }}{{ end -}}
{{- else if include "sanset.vmauthAuth" . -}}
{{- $_ := set $m "bearer_token_file" "/etc/sanset/vmauth/sanset-token" -}}
{{- end -}}
{{- toJson $m -}}
{{- end -}}

{{/* where SANset reads Harvest (config metrics.harvest). Default: Harvest's own
     database (harvest.external.url), never where SANset writes. same_db only
     when Harvest's samples reach SANset's database: the chart's own pollers or
     harvest.external.scrapeTargets. */}}
{{- define "sanset.harvestRead" -}}
{{- $h := .Values.harvest -}}
{{- $x := $h.external | default dict -}}
{{- $m := dict -}}
{{- if $x.url -}}
{{- if or $x.scrapeTargets (and $h.enabled $h.pollers) }}{{ fail "harvest.external.url: Harvest's own database, or pollers/scrapeTargets that write into SANset's, not both" }}{{ end -}}
{{- if and $x.passwordKey $x.bearerTokenKey }}{{ fail "harvest.external: set passwordKey or bearerTokenKey, not both" }}{{ end -}}
{{- $_ := set $m "url" ($x.url | trimSuffix "/") -}}
{{- with $x.username }}{{ $_ := set $m "username" . }}{{ end -}}
{{- with $x.passwordKey }}{{ $_ := set $m "password_key" . }}{{ end -}}
{{- with $x.bearerTokenKey }}{{ $_ := set $m "bearer_token_key" . }}{{ end -}}
{{- with $x.caFile }}{{ $_ := set $m "ca_file" . }}{{ end -}}
{{- if $x.insecureSkipVerify }}{{ $_ := set $m "insecure_skip_verify" true }}{{ end -}}
{{- else if or $x.scrapeTargets (and $h.enabled $h.pollers) -}}
{{- $_ := set $m "same_db" true -}}
{{- end -}}
{{- toJson $m -}}
{{- end -}}

{{/* sanset config.yaml: in-cluster defaults, then the user's config on top. */}}
{{- define "sanset.config" -}}
{{- $n := include "sanset.name" . -}}
{{- $read := include "sanset.readURL" . -}}
{{- $mr := include "sanset.metricsRead" . | fromJson -}}
{{- $defaults := dict
  "collector" (dict
    "listen" ":8080"
    "vmagent_url" (printf "http://%s-vmagent:8429/api/v1/import/prometheus" $n)
    "vmauth_url" $read
    "metrics" (deepCopy $mr)
    "kuparashit_dir" "/kuparashit"
    "topology_path" "/data/topology.db"
    "lease_name" (printf "%s-collector" $n)
    "peer_service" (printf "%s-collector-peers" $n))
  "api" (dict
    "listen" ":8081"
    "collector_url" (printf "http://%s-collector:8080" $n)
    "snapshot_dir" "/data/api"
    "vmauth_url" $read
    "metrics" (deepCopy $mr)
    "auth" (dict "session_key_file" "/etc/sanset/session/session-key")
    "tls" (ternary (dict "cert_file" "/etc/sanset/tls/tls.crt" "key_file" "/etc/sanset/tls/tls.key") (dict) (not (empty .Values.api.tls.secret)))
    "metrics_db" (include "sanset.metricsDB" . | fromJson)
    "settings" (dict
      "file" "/etc/sanset/settings/settings.yaml"
      "configmap" (ternary (printf "%s-settings" $n) "" .Values.api.settings.enabled)
      "editors" (ternary .Values.api.settings.editors "nobody" .Values.api.settings.enabled))
    "upgrade" (dict
      "enabled" (.Values.upgrade.enabled | default false)
      "agent_port" (int .Values.upgrade.agentPort)
      "token_file" "/etc/sanset/upgrade/token"
      "ca_file" "/etc/sanset/upgrade/ca.crt"
      "status_configmap" (printf "%s-upgrade-status" $n))
    "incidents" (dict
      "disabled" (not .Values.api.incidents.enabled)
      "configmap" (ternary (printf "%s-incidents" $n) "" .Values.api.incidents.enabled)
      "webhook_token_file" (ternary (printf "/etc/sanset/secrets/%s" .Values.api.incidents.webhookTokenKey) "" (not (empty .Values.api.incidents.webhookTokenKey))))
    "advisories" (dict
      "keys_file" "/etc/sanset/advisory-keys/release.pub"
      "configmap" (ternary (printf "%s-advisories" $n) "" .Values.api.settings.enabled))
    "interop" (dict
      "configmap" (ternary (printf "%s-interop" $n) "" .Values.api.settings.enabled))
    "memory" (dict
      "disabled" (not .Values.api.memory.enabled)
      "configmap" (ternary (printf "%s-memory" $n) "" .Values.api.memory.enabled)))
  "sources" (list)
  "metrics" (dict "harvest" (include "sanset.harvestRead" . | fromJson)) -}}
{{- if .Values.telemetry.enabled }}
{{- $_ := set $defaults.collector "telemetry" (dict "listen" (printf ":%d" (int .Values.telemetry.port)) "token_file" (printf "/etc/sanset/secrets/%s" .Values.telemetry.tokenKey)) }}
{{- if .Values.telemetry.tlsSecret }}
{{- $_ := set $defaults.collector.telemetry "tls_cert_file" "/etc/sanset/telemetry-tls/tls.crt" }}
{{- $_ := set $defaults.collector.telemetry "tls_key_file" "/etc/sanset/telemetry-tls/tls.key" }}
{{- end }}
{{- end }}
{{- if .Values.victorialogs.enabled }}
{{- $_ := set $defaults.api "events" (dict "url" (printf "http://%s-vlogs:9428" $n) "max_lines" (int .Values.victorialogs.maxLines)) }}
{{- end }}
{{- if .Values.vmfine.enabled }}
{{- /* The 20 s store (vmfine.yaml): the collector writes each copy, the API reads both. */ -}}
{{- $fw := list }}{{- $fr := list }}
{{- range $i := until (int .Values.vmfine.replicas) }}
{{- $u := printf "http://%s-vmfine-%d.%s-vmfine:8428" $n $i $n }}
{{- $fw = append $fw (printf "%s/api/v1/import/prometheus" $u) }}{{- $fr = append $fr $u }}
{{- end }}
{{- $_ := set $defaults.collector "fine_write_urls" $fw }}
{{- $_ := set $defaults.api "fine_read_urls" $fr }}
{{- end }}
{{- toYaml (mustMergeOverwrite $defaults (deepCopy .Values.config)) -}}
{{- end -}}


{{/* the password key and CA of an external VictoriaMetrics, for vmagent and the API */}}
{{- define "sanset.externalMetricsVolumes" -}}
{{- $x := .Values.victoriametrics.external -}}
{{- $key := include "sanset.metricsSecretKey" . }}
{{- if $key }}
- name: secrets
  secret:
    secretName: {{ .Values.credentials.existingSecret }}
    defaultMode: 0440
    items: [{key: {{ $key }}, path: {{ $key }}}]
{{- end }}
{{- if and $x.enabled $x.caFile }}
{{- if .Values.credentials.caSecret }}
- name: ca
  secret: {secretName: {{ .Values.credentials.caSecret }}}
{{- else if .Values.credentials.caConfigMap }}
- name: ca
  configMap: {name: {{ .Values.credentials.caConfigMap }}}
{{- else }}
{{- fail "victoriametrics.external.caFile needs credentials.caSecret or credentials.caConfigMap" }}
{{- end }}
{{- end }}
{{- end -}}

{{/* the Settings overlay ConfigMap, mounted (not subPath) so changes arrive in place */}}
{{- define "sanset.settingsMount" -}}
{{- if .Values.api.settings.enabled }}
- {name: settings, mountPath: /etc/sanset/settings, readOnly: true}
{{- end }}
{{- end -}}
{{- define "sanset.settingsVolume" -}}
{{- if .Values.api.settings.enabled }}
- name: settings
  configMap: {name: {{ include "sanset.name" . }}-settings, optional: true}
{{- end }}
{{- end -}}

{{/* the brain's GitLab token Secret (key gitlab-token), "" = none (docs/brain.md) */}}
{{- define "sanset.brainSecret" -}}
{{- if .Values.brain.existingSecret -}}
{{- .Values.brain.existingSecret -}}
{{- else if .Values.brain.secret -}}
{{- include "sanset.name" . }}-brain
{{- end -}}
{{- end -}}
{{/* mounted read only at /etc/sanset/brain (brain.token_file's default); optional, so a missing Secret never blocks a pod */}}
{{- define "sanset.brainMount" -}}
{{- if include "sanset.brainSecret" . }}
- {name: brain, mountPath: /etc/sanset/brain, readOnly: true}
{{- end }}
{{- end -}}
{{- define "sanset.brainVolume" -}}
{{- with include "sanset.brainSecret" . }}
# No subPath: a token saved on Settings arrives in place within a minute.
- name: brain
  secret:
    secretName: {{ . }}
    optional: true
    defaultMode: 0440
    items: [{key: gitlab-token, path: gitlab-token}]
{{- end }}
{{- end -}}

{{/* "true" when the api needs its own service account: the Settings screen or the upgrade status */}}
{{- define "sanset.apiAccount" -}}
{{- if or .Values.api.settings.enabled .Values.upgrade.enabled .Values.api.incidents.enabled .Values.api.memory.enabled }}true{{ end -}}
{{- end -}}

{{/* priorityClassName for a tier: include with (dict "ctx" $ "tier" "critical") */}}
{{- define "sanset.priorityName" -}}
{{- $p := index .ctx.Values.priorityClasses .tier -}}
{{- $p.name | default (printf "%s-%s" (include "sanset.name" .ctx) .tier) -}}
{{- end -}}
{{- define "sanset.priority" -}}
{{- if .ctx.Values.priorityClasses.enabled -}}
priorityClassName: {{ include "sanset.priorityName" . }}
{{- end -}}
{{- end -}}

{{/* storageClassName for one component: (dict "ctx" $ "sc" .Values.x.persistence.storageClass) */}}
{{- define "sanset.storageClassFor" -}}
{{- with (.sc | default .ctx.Values.global.storageClass) }}
storageClassName: {{ . }}
{{- end }}
{{- end -}}

{{/* Go runtime sized from this container's limits (sanset sets GOMEMLIMIT
     to 85% of SANSET_MEMORY_LIMIT). Without limits Kubernetes passes the
     node's allocatable, which is harmless. Include with the container name. */}}
{{- define "sanset.goEnv" -}}
- name: GOMAXPROCS
  valueFrom: {resourceFieldRef: {containerName: {{ .c }}, resource: limits.cpu, divisor: "1"}}
- name: SANSET_MEMORY_LIMIT
  valueFrom: {resourceFieldRef: {containerName: {{ .c }}, resource: limits.memory, divisor: "1"}}
{{- with .ctx.Values.global.timeZone }}
- name: TZ
  value: {{ . | quote }}
{{- end }}
{{- with .ctx.Values.global.logFormat }}
- name: SANSET_LOG_FORMAT
  value: {{ . | quote }}
{{- end }}
{{- with .ctx.Values.global.logLevel }}
- name: SANSET_LOG_LEVEL
  value: {{ . | quote }}
{{- end }}
{{- if not .ctx.Values.victoriametrics.external.enabled }}
# vmauth serves /replica/0 .. /replica/<n-1>: the replica check asks only those.
- name: SANSET_VM_REPLICAS
  value: {{ .ctx.Values.victoriametrics.replicas | quote }}
{{- end }}
{{- end -}}

{{/* even spread over nodes, soft: (dict "labels" <matchLabels>) */}}
{{- define "sanset.topologySpread" -}}
topologySpreadConstraints:
  - maxSkew: 1
    topologyKey: kubernetes.io/hostname
    whenUnsatisfiable: ScheduleAnyway
    labelSelector:
      matchLabels: {{- toYaml .labels | nindent 8 }}
{{- end -}}

{{/* the one Secret key an external VictoriaMetrics needs (password or bearer token), "" if none */}}
{{- define "sanset.metricsSecretKey" -}}
{{- $x := .Values.victoriametrics.external -}}
{{- if $x.enabled -}}
{{- if and $x.passwordKey $x.bearerTokenKey }}{{ fail "victoriametrics.external: set passwordKey or bearerTokenKey, not both" }}{{ end -}}
{{- $x.passwordKey | default $x.bearerTokenKey | default "" -}}
{{- end -}}
{{- end -}}

{{/* the metrics database as deployed, for the Settings screen (api.metrics_db) */}}
{{- define "sanset.metricsDB" -}}
{{- $v := .Values.victoriametrics -}}
{{- $x := $v.external -}}
{{- $m := dict "release" .Release.Name "namespace" .Release.Namespace -}}
{{- if $x.enabled -}}
{{- $_ := set $m "mode" "external" -}}
{{- $_ := set $m "write_urls" $x.writeURLs -}}
{{- $_ := set $m "read_url" (trimSuffix "/" $x.readURL) -}}
{{- with $x.username }}{{ $_ := set $m "username" . }}{{ end -}}
{{- with $x.passwordKey }}{{ $_ := set $m "password_key" . }}{{ end -}}
{{- with $x.bearerTokenKey }}{{ $_ := set $m "bearer_token_key" . }}{{ end -}}
{{- with $x.caFile }}{{ $_ := set $m "ca_file" . }}{{ end -}}
{{- if $x.insecureSkipVerify }}{{ $_ := set $m "insecure_skip_verify" true }}{{ end -}}
{{- else -}}
{{- $_ := set $m "mode" "builtin" -}}
{{- $_ := set $m "replicas" (int $v.replicas) -}}
{{- $_ := set $m "retention" (toString $v.retention) -}}
{{- with $v.dedupInterval }}{{ $_ := set $m "dedup" (toString .) }}{{ end -}}
{{- with $v.minFreeDiskSpace }}{{ $_ := set $m "min_free_disk" (toString .) }}{{ end -}}
{{- with $v.persistence.size }}{{ $_ := set $m "disk_size" (toString .) }}{{ end -}}
{{- with $v.persistence.storageClass }}{{ $_ := set $m "storage_class" . }}{{ end -}}
{{- end -}}
{{- toJson $m -}}
{{- end -}}

{{/* keys of credentials.existingSecret the api mounts at /etc/sanset/secrets:
     the external VictoriaMetrics password or token, the files that
     config.api.ai.key_file and config.api.mcp.tokens_file name there, and
     api.secretKeys. Never the source passwords. JSON list. */}}
{{- define "sanset.apiSecretKeys" -}}
{{- $keys := list -}}
{{- with include "sanset.metricsSecretKey" . }}{{ $keys = append $keys . }}{{ end -}}
{{- $api := .Values.config.api | default dict -}}
{{- $ai := $api.ai | default dict -}}
{{- $mcp := $api.mcp | default dict -}}
{{- range $f := list ($ai.key_file | default "") ($mcp.tokens_file | default "") -}}
{{- if hasPrefix "/etc/sanset/secrets/" $f }}{{ $keys = append $keys (trimPrefix "/etc/sanset/secrets/" $f) }}{{ end -}}
{{- end -}}
{{- $hx := .Values.harvest.external | default dict -}}
{{- if $hx.url }}{{ with $hx.passwordKey }}{{ $keys = append $keys . }}{{ end }}{{ with $hx.bearerTokenKey }}{{ $keys = append $keys . }}{{ end }}{{ end -}}
{{- range .Values.api.secretKeys }}{{ $keys = append $keys . }}{{ end -}}
{{- with .Values.api.incidents.webhookTokenKey }}{{ $keys = append $keys . }}{{ end -}}
{{- toJson (uniq $keys) -}}
{{- end -}}

{{/* the Secret holding the session-key */}}
{{- define "sanset.sessionSecret" -}}
{{- .Values.api.session.existingSecret | default (printf "%s-session" (include "sanset.name" .)) -}}
{{- end -}}

{{/* sanset.defaults: every key of this chart's values.yaml that .Values lacks
     is added (never overwriting one that is there). helm upgrade
     --reuse-values renders this chart with the OLD chart's defaults, which
     lack the keys added since (api.incidents, upgrade, ...): without this the
     upgrade stops on "nil pointer evaluating interface {}.enabled". When keys
     were missing, .Values.sansetOldDefaults is set and NOTES says to use
     --reset-then-reuse-values, as the old defaults (sizes, image tags) stay.
     Every template includes it first. */}}
{{- define "sanset.defaults" -}}
{{- $st := dict "added" false -}}
{{- include "sanset.fill" (dict "dst" .Values "src" (.Files.Get "files/defaults.yaml" | fromYaml) "st" $st) -}}
{{- if $st.added }}{{ $_ := set .Values "sansetOldDefaults" true }}{{ end -}}
{{- end -}}
{{- define "sanset.fill" -}}
{{- $dst := .dst -}}
{{- $st := .st -}}
{{- range $k, $v := .src -}}
{{- if not (hasKey $dst $k) -}}
{{- $_ := set $dst $k (deepCopy $v) -}}
{{- $_ := set $st "added" true -}}
{{- else if and (kindIs "map" $v) (kindIs "map" (index $dst $k)) -}}
{{- include "sanset.fill" (dict "dst" (index $dst $k) "src" $v "st" $st) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/* the kuparashit volume source: the default emptyDir goes when another
     source (nfs, hostPath, persistentVolumeClaim...) is set, as Helm merges
     the two and a volume may have only one. */}}
{{- define "sanset.kuparashitVolume" -}}
{{- $v := .Values.kuparashit.volume | default dict -}}
{{- $other := omit $v "emptyDir" -}}
{{- if $other }}{{ $v = $other }}{{ end -}}
{{- if not $v }}{{ $v = dict "emptyDir" dict }}{{ end -}}
{{- toYaml $v -}}
{{- end -}}

{{/* ONTAP delay centers -> Harvest's resource label (Harvest 24.11 WorkloadDetailVolume). */}}
{{- define "sanset.harvestDelayCenters" -}}
CPU_dblade: backend
CPU_nblade: frontend
DELAY_CENTER_CLOUD_IO: cloud
DELAY_CENTER_CLUSTER_INTERCONNECT: cluster
DELAY_CENTER_DISK_IO: disk
DELAY_CENTER_NETWORK: network
DELAY_CENTER_NVLOG_TRANSFER: nvlog
DELAY_CENTER_QOS_LIMIT: throttle
DELAY_CENTER_WAFL_SUSP_OTHER: suspend
DELAY_CENTER_QOS_MIN_THROUGHPUT: qos_min
DELAY_CENTER_WAFL_SUSP_CP: cp
DELAY_CENTER_FLEXCACHE_RAL: flexcache_ral
DELAY_CENTER_FLEXCACHE_SPINHI: flexcache_spinhi
DELAY_CENTER_SYNC_REPL: sync_repl
DELAY_CENTER_COP: cop
DELAY_CENTER_WAFL_ADM_CTRL: admission
{{- end -}}
