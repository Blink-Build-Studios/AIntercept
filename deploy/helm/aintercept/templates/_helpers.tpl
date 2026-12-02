{{/* Common labels applied to every object. */}}
{{- define "aintercept.labels" -}}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/part-of: aintercept
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version }}
{{- end -}}

{{/*
Fully-qualified image ref: repository@digest when a digest is set (immutable;
what production deploys use), else repository:tag.
*/}}
{{- define "aintercept.image" -}}
{{- if .digest -}}
{{ .repository }}@{{ .digest }}
{{- else -}}
{{ .repository }}:{{ .tag }}
{{- end -}}
{{- end -}}

{{/* The images built here: an empty tag is the chart's own release, v<appVersion>. */}}
{{- define "aintercept.ainterceptImage" -}}
{{ include "aintercept.image" (merge (dict "tag" (.Values.images.aintercept.tag | default (printf "v%s" .Chart.AppVersion))) .Values.images.aintercept) }}
{{- end -}}

{{- define "aintercept.apiImage" -}}
{{ include "aintercept.image" (merge (dict "tag" (.Values.images.api.tag | default (printf "v%s" .Chart.AppVersion))) .Values.images.api) }}
{{- end -}}

{{- define "aintercept.envoyImage" -}}
{{ include "aintercept.image" .Values.images.envoy }}
{{- end -}}

{{/* The Envoy config, rendered (it carries chart conditionals). */}}
{{/*
The resolvers Envoy uses for the REAL provider hostnames, one cares
socket_address per entry. Never point these at anything that sees the
client-side DNS override, or traffic loops back into the proxy.
*/}}
{{- define "aintercept.upstreamResolvers" -}}
{{- $r := .Values.envoy.upstreamDnsResolvers | default (list "1.1.1.1" "8.8.8.8") -}}
{{- range $i, $addr := $r }}
{{- if $i }}{{ "\n" }}{{ end -}}
- socket_address: { address: {{ $addr | quote }}, port_value: 53 }
{{- end }}
{{- end -}}

{{/*
Scheduling fields for a pod spec, from a component's values block:
nodeSelector, tolerations, affinity, topologySpreadConstraints. Each renders
only when set, so an unset block leaves the pod spec unchanged.
*/}}
{{- define "aintercept.scheduling" -}}
{{- with .nodeSelector }}
nodeSelector:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .tolerations }}
tolerations:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .affinity }}
affinity:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .topologySpreadConstraints }}
topologySpreadConstraints:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end -}}

{{/*
Pod-template annotations for the workers or the API, the two components that
read postgres.existingSecret: the component's podAnnotations, plus
postgres.secretVersion when set, so changing it rolls their pods onto the
Secret's new DSNs. Empty when there are none.
*/}}
{{- define "aintercept.dsnPodAnnotations" -}}
{{- $a := deepCopy (.c.podAnnotations | default dict) -}}
{{- with .root.Values.postgres.secretVersion -}}
{{- $_ := set $a "aintercept/postgres-secret-version" (toString .) -}}
{{- end -}}
{{- with $a }}{{ toYaml . }}{{ end -}}
{{- end -}}

{{/* ServiceAccount name for worker or api: serviceAccount.name, else aintercept-<component>. */}}
{{- define "aintercept.readerServiceAccountName" -}}
{{- $sa := .c.serviceAccount | default dict -}}
{{ $sa.name | default (printf "aintercept-%s" .component) }}
{{- end -}}

{{- define "aintercept.envoyConfig" -}}
{{- include "aintercept.checkAllowlist" . -}}
{{ tpl (.Files.Get "files/envoy.multi.yaml") . }}
{{- end -}}

{{/*
interception.allowlist as a JSON list: each entry trimmed and lowercased,
blanks and repeats dropped, in order. Envoy's filter chain serves exactly these
and certsvc mints for them. Fails on an entry that isn't a hostname, or "*."
and a hostname of two labels or more: never "*", a partial wildcard, a port or
a URL, so the proxy never serves more than it lists.
*/}}
{{- define "aintercept.allowlist" -}}
{{- $out := list -}}
{{- range splitList "," .Values.interception.allowlist -}}
{{- $h := trim . | lower -}}
{{- if and $h (not (has $h $out)) -}}
{{- if not (regexMatch "^(\\*\\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$" $h) -}}
{{- fail (printf "interception.allowlist: %q isn't a hostname or *.<domain> (a wildcard matches one label under a domain of two labels or more)" $h) -}}
{{- end -}}
{{- $out = append $out $h -}}
{{- end -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{/*
The hosts with a dedicated route in files/envoy.multi.yaml, as JSON
{host: {cluster, ws}}, read from each virtual host's enforceRoutes include,
which names its host and clusters. Every other allowlisted host goes to the
catch-all.
*/}}
{{- define "aintercept.dedicatedUpstreams" -}}
{{- $m := dict -}}
{{- range regexFindAll "\"aintercept.enforceRoutes\" \\(dict \"host\" \"[^\"]+\" \"cluster\" \"[^\"]+\" \"ws\" \"[^\"]*\"" (.Files.Get "files/envoy.multi.yaml") -1 -}}
{{- $f := regexFindAll "\"[^\"]*\"" . -1 -}}
{{- $_ := set $m (index $f 2 | trimAll "\"") (dict "cluster" (index $f 4 | trimAll "\"") "ws" (index $f 6 | trimAll "\"")) -}}
{{- end -}}
{{- toJson $m -}}
{{- end -}}

{{/*
The allowlisted hosts without a dedicated route, as a JSON list: the catch-all
virtual host's domains.
*/}}
{{- define "aintercept.catchallHosts" -}}
{{- $dedicated := include "aintercept.dedicatedUpstreams" . | fromJson -}}
{{- $out := list -}}
{{- range include "aintercept.allowlist" . | fromJsonArray -}}
{{- if not (hasKey $dedicated .) -}}
{{- $out = append $out . -}}
{{- end -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{/*
The clusters that carry a host's traffic, as JSON {cluster, ws}: its dedicated
route's, else the catch-all's (the dynamic forward proxy, which connects to the
host the request names). For anything that sends an allowlisted host's
requests on to its upstream. Takes (dict "root" $ "host" <host>).
*/}}
{{- define "aintercept.upstreamFor" -}}
{{- $dedicated := include "aintercept.dedicatedUpstreams" .root | fromJson -}}
{{- toJson (get $dedicated .host | default (dict "cluster" "upstream_dynamic" "ws" "upstream_dynamic_ws")) -}}
{{- end -}}

{{/*
A virtual host's routes to one upstream ({cluster, ws}): WebSocket upgrades to
the ws cluster (HTTP/1.1 upstream; none when ws is empty), everything else to
cluster, streaming (no timeout, 300 s idle), as the dedicated routes do.
*/}}
{{- define "aintercept.upstreamRoutes" -}}
{{- if .ws }}
- match:
    prefix: "/"
    headers: [{ name: upgrade, string_match: { exact: websocket, ignore_case: true } }]
  route: { cluster: {{ .ws }}, timeout: 0s, idle_timeout: 300s }
{{- end }}
- match: { prefix: "/" }
  route: { cluster: {{ .cluster }}, timeout: 0s, idle_timeout: 300s }
{{- end -}}

{{/*
The catch-all's :authority check (Lua; on only for the catchall virtual host).
The catch-all forwards to whatever host a request names, so a request is
refused with 421 Misdirected Request unless its :authority is the connection's
SNI and one of the catch-all's hosts: an exact entry, or one label under a
wildcard entry's domain (the leaf certsvc mints for "*.<domain>" covers no
more). A client that coalesced connections retries on a new one.
*/}}
{{- define "aintercept.authorityCheck" -}}
local exact = {
{{- range include "aintercept.catchallHosts" . | fromJsonArray }}
{{- if not (hasPrefix "*." .) }}
  [{{ . | quote }}] = true,
{{- end }}
{{- end }}
}
local wildcard = {
{{- range include "aintercept.catchallHosts" . | fromJsonArray }}
{{- if hasPrefix "*." . }}
  [{{ trimPrefix "*." . | quote }}] = true,
{{- end }}
{{- end }}
}
function envoy_on_request(handle)
  local host = string.lower(handle:headers():get(":authority") or "")
  local sni = string.lower(handle:streamInfo():requestedServerName() or "")
  local domain = string.match(host, "^[^.]+%.(.+)$")
  if host == "" or host ~= sni or not (exact[host] or (domain and wildcard[domain])) then
    handle:respond({[":status"] = "421", ["content-type"] = "text/plain"}, "misdirected request\n")
  end
end
{{- end -}}

{{/*
Fail the render when a host with a dedicated route isn't allowlisted: Envoy
serves only the allowlist, so its route would be dead. (An allowlisted host
without one goes to the catch-all.)
*/}}
{{- define "aintercept.checkAllowlist" -}}
{{- $allow := include "aintercept.allowlist" . | fromJsonArray -}}
{{- range $host, $_ := include "aintercept.dedicatedUpstreams" . | fromJson -}}
{{- if not (has $host $allow) -}}
{{- fail (printf "interception.allowlist is missing %q, which has a dedicated route in files/envoy.multi.yaml: add it back, or remove its virtual host and clusters" $host) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
Name of the Secret holding static object-store credentials (DO/MinIO): the
user-supplied existingSecret, or the chart-created one.
*/}}
{{- define "aintercept.objectStoreSecret" -}}
{{- if .Values.objectStore.existingSecret -}}
{{ .Values.objectStore.existingSecret }}
{{- else -}}
aintercept-objectstore
{{- end -}}
{{- end -}}

{{/*
Validate required values early with a clear message rather than a confusing
runtime failure in-cluster.
*/}}
{{- define "aintercept.validate" -}}
{{- with .Values.api.auth -}}
{{- if and (or .jwtHeader .jwksUrl .audience .issuer) (not (and .jwtHeader .jwksUrl .audience)) -}}
{{- fail "api.auth needs jwtHeader, jwksUrl and audience together (issuer is optional)" -}}
{{- end -}}
{{- end -}}
{{- $exposed := or .Values.api.networkPolicy.ingressFrom (ne .Values.api.service.type "ClusterIP") .Values.api.httpRoute.enabled -}}
{{- if and .Values.api.enabled .Values.api.mcp.enabled (not .Values.api.auth.jwtHeader) -}}
{{- fail "api.mcp.enabled serves every row and raw file: it needs api.auth (the identity-aware proxy's assertion check), whatever allowUnauthenticated says" -}}
{{- end -}}
{{- if and .Values.api.enabled $exposed (not .Values.api.auth.jwtHeader) (not .Values.api.auth.allowUnauthenticated) -}}
{{- fail "exposing the API (api.networkPolicy.ingressFrom, api.service.type or api.httpRoute) needs api.auth: the UI shows per-person data. Configure the identity-aware proxy's assertion check, or set api.auth.allowUnauthenticated=true deliberately" -}}
{{- end -}}
{{- if and .Values.api.httpRoute.enabled (not .Values.api.httpRoute.parentRefs) -}}
{{- fail "api.httpRoute.enabled needs api.httpRoute.parentRefs (the Gateway to attach to)" -}}
{{- end -}}
{{- with .Values.interceptor -}}
{{- if and .enforce (not .endpoint) -}}
{{- fail "interceptor.enforce needs interceptor.endpoint: enforced calls go through the Interceptor" -}}
{{- end -}}
{{- if and .enforce (lt (int $.Values.envoy.autoscaling.minReplicas) 2) -}}
{{- fail "interceptor.enforce needs envoy.autoscaling.minReplicas >= 2: enforced calls are refused while no observer is up, and each envoy pod runs one" -}}
{{- end -}}
{{- if not (has (.onError | default "deny") (list "deny" "allow")) -}}
{{- fail "interceptor.onError must be deny or allow" -}}
{{- end -}}
{{- if and .contract (ne (toString .contract) "v2") -}}
{{- fail "interceptor.contract: Interceptor contract v1 was removed; v2 is the only one, so remove the setting and port the Interceptor (docs/INTERCEPTOR.md)" -}}
{{- end -}}
{{- $sat := .serviceAccountToken | default dict -}}
{{- if and $sat.enabled .tokenSecret -}}
{{- fail "interceptor: tokenSecret or serviceAccountToken, not both" -}}
{{- end -}}
{{- if and $sat.enabled (not $sat.audience) -}}
{{- fail "interceptor.serviceAccountToken.audience is required: the Interceptor must check it, so a token for one service can't be replayed to another" -}}
{{- end -}}
{{- if and $sat.enabled (lt (int ($sat.expirationSeconds | default 600)) 600) -}}
{{- fail "interceptor.serviceAccountToken.expirationSeconds must be at least 600 (Kubernetes' minimum)" -}}
{{- end -}}
{{- $allow := include "aintercept.allowlist" $ | fromJsonArray -}}
{{- $dedicated := include "aintercept.dedicatedUpstreams" $ | fromJson -}}
{{- range .enforce -}}
{{- if not (has .host $allow) -}}
{{- fail (printf "interceptor.enforce host %q isn't in interception.allowlist" .host) -}}
{{- end -}}
{{- if not (hasKey $dedicated .host) -}}
{{- fail (printf "interceptor.enforce host %q has no dedicated route: the catch-all, which serves it, is observe only. Enforcing it needs its own virtual host and clusters in files/envoy.multi.yaml (docs/PROVIDERS.md)" .host) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if not .Values.objectStore.bucket -}}
{{- fail "objectStore.bucket is required" -}}
{{- end -}}
{{- if not .Values.objectStore.region -}}
{{- fail "objectStore.region is required" -}}
{{- end -}}
{{- if not (or .Values.observer.keyHashSalt .Values.observer.keyHashSaltSecret .Values.observer.keyHashSaltSecretsManagerId) -}}
{{- fail "a key-hash salt is required (observer.keyHashSaltSecretsManagerId, keyHashSaltSecret, or keyHashSalt): without a salt, key_hash is a reversible sha256(key). Generate one: openssl rand -hex 32" -}}
{{- end -}}
{{- if eq .Values.cloud "digitalocean" -}}
{{- if not .Values.objectStore.endpoint -}}
{{- fail "objectStore.endpoint is required for cloud=digitalocean (e.g. https://nyc3.digitaloceanspaces.com)" -}}
{{- end -}}
{{- if not .Values.objectStore.existingSecret -}}
{{- if or (not .Values.objectStore.accessKeyId) (not .Values.objectStore.secretAccessKey) -}}
{{- fail "cloud=digitalocean needs object-store credentials: set objectStore.existingSecret (recommended) or objectStore.accessKeyId + secretAccessKey" -}}
{{- end -}}
{{- end -}}
{{- else if eq .Values.cloud "aws" -}}
{{- /* AWS credentials come from EKS Pod Identity (an association made outside
the cluster; nothing to set here) or IRSA (serviceAccount.roleArn). */ -}}
{{- if not .Values.postgres.inCluster.enabled -}}
{{- if not .Values.postgres.caConfigMap -}}
{{- fail "cloud=aws with RDS (postgres.inCluster.enabled=false) needs postgres.caConfigMap: the ConfigMap holding the RDS CA bundle the DSNs' sslrootcert names (docs/PRODUCTION.md §5b2)" -}}
{{- end -}}
{{- if not .Values.postgres.existingSecret -}}
{{- fail "cloud=aws with RDS (postgres.inCluster.enabled=false) needs postgres.existingSecret: the Secret holding the workers' and the API's DSNs (keys worker-url, api-url; docs/PRODUCTION.md §5b2)" -}}
{{- end -}}
{{- end -}}
{{- else -}}
{{- fail (printf "cloud must be 'aws' or 'digitalocean', got %q" .Values.cloud) -}}
{{- end -}}
{{- end -}}

{{/* The interception mode, validated: content-free (default) or full. */}}
{{- define "aintercept.interceptionMode" -}}
{{- $m := .Values.interceptionMode | default "content-free" -}}
{{- if not (has $m (list "content-free" "full")) -}}
{{- fail (printf "interceptionMode must be content-free or full, not %q" $m) -}}
{{- end -}}
{{- $m -}}
{{- end }}

{{/*
Enforced routes for one virtual host (interceptor.enforce): for each path
prefix in scope (the whole host when no paths are listed), a WebSocket upgrade
route and a default route through the enforcing filter, ahead of the host's
observe routes. Empty when the host isn't in an enforce scope.
*/}}
{{- define "aintercept.enforceRoutes" -}}
{{- $root := . -}}
{{- range ((.values.interceptor | default dict).enforce | default list) }}
{{- if eq .host $root.host }}
{{- range (.paths | default (list "/")) }}
{{- if $root.ws }}
- match:
    prefix: {{ . | quote }}
    headers: [{ name: upgrade, string_match: { exact: websocket, ignore_case: true } }]
  route: { cluster: {{ $root.ws }}, timeout: 0s, idle_timeout: 300s }
  typed_per_filter_config:
    envoy.filters.http.ext_proc:
      "@type": type.googleapis.com/envoy.extensions.filters.http.ext_proc.v3.ExtProcPerRoute
      disabled: true
    aintercept.enforce:
      "@type": type.googleapis.com/envoy.extensions.filters.http.ext_proc.v3.ExtProcPerRoute
      overrides: {}
{{- end }}
- match: { prefix: {{ . | quote }} }
  route: { cluster: {{ $root.cluster }}, timeout: 0s, idle_timeout: 300s }
  typed_per_filter_config:
    envoy.filters.http.ext_proc:
      "@type": type.googleapis.com/envoy.extensions.filters.http.ext_proc.v3.ExtProcPerRoute
      disabled: true
    aintercept.enforce:
      "@type": type.googleapis.com/envoy.extensions.filters.http.ext_proc.v3.ExtProcPerRoute
      overrides: {}
{{- end }}
{{- end }}
{{- end }}
{{- end }}
