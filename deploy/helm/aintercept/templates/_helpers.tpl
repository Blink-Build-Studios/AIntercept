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
The dedicated routes, in order, as a JSON list of {name, host, cluster, ws}.
A host here, when it's in interception.allowlist, gets its own virtual host
(name) and clusters in files/envoy.multi.yaml: cluster, a LOGICAL_DNS cluster
to the host with its SNI and SAN pinned (aintercept.upstreamCluster), and ws,
its HTTP/1.1 sibling for WebSocket upgrades (none when empty). Only a host
here can be enforced on (interceptor.enforce). Every other allowlisted host
goes to the catch-all. Removing a host from the allowlist removes its routes.

- cloudflare-ech.com: with Encrypted Client Hello the outer SNI is the
  provider's public name. Completing that handshake as the public name (with
  no ECH retry configs) makes the browser retry without ECH, sending the real
  SNI (RFC 9849, the "split mode"/middlebox fallback). No requests are
  expected on this host itself.
- *.oaiusercontent.com: the upstream is whatever host the client named,
  resolved by the dynamic forward proxy and verified against that name.
*/}}
{{- define "aintercept.dedicatedRoutes" -}}
{{- toJson (list
  (dict "name" "anthropic" "host" "api.anthropic.com" "cluster" "upstream_anthropic" "ws" "upstream_anthropic_ws")
  (dict "name" "openai" "host" "api.openai.com" "cluster" "upstream_openai" "ws" "upstream_openai_ws")
  (dict "name" "chatgpt" "host" "chatgpt.com" "cluster" "upstream_chatgpt" "ws" "upstream_chatgpt_ws")
  (dict "name" "chatgpt_ab" "host" "ab.chatgpt.com" "cluster" "upstream_chatgpt_ab" "ws" "upstream_chatgpt_ab_ws")
  (dict "name" "ech_public_name" "host" "cloudflare-ech.com" "cluster" "upstream_ech_public_name" "ws" "upstream_ech_public_name_ws")
  (dict "name" "openai_bzr" "host" "bzr.openai.com" "cluster" "upstream_openai_bzr" "ws" "upstream_openai_bzr_ws")
  (dict "name" "claude_analytics" "host" "a.claude.ai" "cluster" "upstream_claude_analytics" "ws" "upstream_claude_analytics_ws")
  (dict "name" "chatgpt_wshost" "host" "ws.chatgpt.com" "cluster" "upstream_chatgpt_wshost" "ws" "upstream_chatgpt_wshost_ws")
  (dict "name" "claude_web" "host" "claude.ai" "cluster" "upstream_claude_web" "ws" "upstream_claude_web_ws")
  (dict "name" "wildcard_oaiusercontent_com" "host" "*.oaiusercontent.com" "cluster" "upstream_dynamic" "ws" "")
  (dict "name" "gemini" "host" "generativelanguage.googleapis.com" "cluster" "upstream_gemini" "ws" "upstream_gemini_ws")
) -}}
{{- end -}}

{{/* The dedicated routes as JSON {host: {cluster, ws}}. */}}
{{- define "aintercept.dedicatedUpstreams" -}}
{{- $m := dict -}}
{{- range include "aintercept.dedicatedRoutes" . | fromJsonArray -}}
{{- $_ := set $m .host (dict "cluster" .cluster "ws" .ws) -}}
{{- end -}}
{{- toJson $m -}}
{{- end -}}

{{/*
A verified upstream cluster for a dedicated route: (dict "name" "host" "root"
and "http1" for a WebSocket sibling).

Upstream TLS verification is ON against the public root bundle: the
interception CA is never trusted here and verification is never disabled.
LOGICAL_DNS through envoy.upstreamDnsResolvers resolves the real provider
whatever a client's DNS override says, closing the proxy-loop risk. The SNI
and SAN match are the host's.

AWS NAT gateways (and other stateful NATs/firewalls) silently expire an idle
TCP flow (350 s on AWS) and answer the next packet with a RST, so a pooled
upstream connection that sat idle past that fails the next request in ~2 ms
with 503 UC. TCP keepalive keeps the flow alive while a connection is open;
idle_timeout (60 s with no requests) closes unused ones well first.

HTTP/2: allow_connect enables extended CONNECT (RFC 8441), how a WebSocket
upgrade is carried when Envoy speaks h2 upstream. Browser-like settings
(Chrome's HPACK table and window sizes): bot management fingerprints the
upstream connection, which Envoy originates (docs/INTERCEPTION_ISSUES.md B2).
WebSocket siblings speak HTTP/1.1 only: providers reject WebSocket over h2.
*/}}
{{- define "aintercept.upstreamCluster" -}}
- name: {{ .name }}
  type: LOGICAL_DNS
  connect_timeout: 5s
  upstream_connection_options:
    tcp_keepalive: { keepalive_time: 60, keepalive_interval: 20, keepalive_probes: 3 }
  dns_lookup_family: V4_PREFERRED
  typed_dns_resolver_config:
    name: envoy.network.dns_resolver.cares
    typed_config:
      "@type": type.googleapis.com/envoy.extensions.network.dns_resolver.cares.v3.CaresDnsResolverConfig
      use_resolvers_as_fallback: false
      resolvers:
        {{- include "aintercept.upstreamResolvers" .root | nindent 8 }}
      dns_resolver_options:
        use_tcp_for_dns_lookups: false
  typed_extension_protocol_options:
    envoy.extensions.upstreams.http.v3.HttpProtocolOptions:
      "@type": type.googleapis.com/envoy.extensions.upstreams.http.v3.HttpProtocolOptions
      common_http_protocol_options:
        idle_timeout: 60s
{{- if .http1 }}
      explicit_http_config:
        http_protocol_options: {}
{{- else }}
      auto_config:
        http2_protocol_options:
          allow_connect: true
          hpack_table_size: 65536
          initial_stream_window_size: 6291456
          initial_connection_window_size: 15728640
        http_protocol_options: {}
{{- end }}
  load_assignment:
    cluster_name: {{ .name }}
    endpoints:
      - lb_endpoints:
          - endpoint:
              address:
                socket_address: { address: {{ .host }}, port_value: 443 }
  transport_socket:
    name: envoy.transport_sockets.tls
    typed_config:
      "@type": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.UpstreamTlsContext
      sni: {{ .host }}
      common_tls_context:
        alpn_protocols: {{ if .http1 }}["http/1.1"]{{ else }}["h2", "http/1.1"]{{ end }}
        tls_params:
          {{- include "aintercept.upstreamTLSParams" . | nindent 10 }}
        validation_context:
          trusted_ca: { filename: /etc/ssl/certs/ca-certificates.crt }
          match_typed_subject_alt_names:
            - san_type: DNS
              matcher: { exact: {{ .host }} }
{{- end -}}

{{/*
A dynamic forward proxy cluster on dfp_cache (the filter's DNS cache, whose
anchor is in files/envoy.multi.yaml): (dict "name" and "http1" for the
catch-all's WebSocket sibling). The upstream SNI and the SAN check come from
the request's :authority (auto_sni, auto_san_validation), against the system
trust store.
*/}}
{{- define "aintercept.dynamicCluster" -}}
- name: {{ .name }}
  connect_timeout: 5s
  upstream_connection_options:
    tcp_keepalive: { keepalive_time: 60, keepalive_interval: 20, keepalive_probes: 3 }
  lb_policy: CLUSTER_PROVIDED
  cluster_type:
    name: envoy.clusters.dynamic_forward_proxy
    typed_config:
      "@type": type.googleapis.com/envoy.extensions.clusters.dynamic_forward_proxy.v3.ClusterConfig
      dns_cache_config: *dfp_cache
  typed_extension_protocol_options:
    envoy.extensions.upstreams.http.v3.HttpProtocolOptions:
      "@type": type.googleapis.com/envoy.extensions.upstreams.http.v3.HttpProtocolOptions
      common_http_protocol_options:
        idle_timeout: 60s
      upstream_http_protocol_options: { auto_sni: true, auto_san_validation: true }
{{- if .http1 }}
      explicit_http_config:
        http_protocol_options: {}
{{- else }}
      auto_config:
        http2_protocol_options: {}
        http_protocol_options: {}
{{- end }}
  transport_socket:
    name: envoy.transport_sockets.tls
    typed_config:
      "@type": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.UpstreamTlsContext
      common_tls_context:
        alpn_protocols: {{ if .http1 }}["http/1.1"]{{ else }}["h2", "http/1.1"]{{ end }}
        tls_params:
          {{- include "aintercept.upstreamTLSParams" . | nindent 10 }}
        validation_context:
          trusted_ca: { filename: /etc/ssl/certs/ca-certificates.crt }
{{- end -}}

{{/*
Upstream TLS parameters: Chrome's. TLS 1.3, its cipher order, curves (incl. the
X25519MLKEM768 hybrid) and signature algorithms. Envoy's default is a TLS
1.2-only, 6-cipher hello that no browser sends; bot management scores that
against the client's browser User-Agent. Matches Chrome's JA4 cipher hash;
GREASE and a few browser-only extensions can't be set.
*/}}
{{- define "aintercept.upstreamTLSParams" -}}
tls_minimum_protocol_version: TLSv1_2
tls_maximum_protocol_version: TLSv1_3
cipher_suites: [ECDHE-ECDSA-AES128-GCM-SHA256, ECDHE-RSA-AES128-GCM-SHA256, ECDHE-ECDSA-AES256-GCM-SHA384, ECDHE-RSA-AES256-GCM-SHA384, ECDHE-ECDSA-CHACHA20-POLY1305, ECDHE-RSA-CHACHA20-POLY1305, ECDHE-RSA-AES128-SHA, ECDHE-RSA-AES256-SHA, AES128-GCM-SHA256, AES256-GCM-SHA384, AES128-SHA, AES256-SHA]
ecdh_curves: [X25519MLKEM768, X25519, P-256, P-384]
signature_algorithms: [ecdsa_secp256r1_sha256, rsa_pss_rsae_sha256, rsa_pkcs1_sha256, ecdsa_secp384r1_sha384, rsa_pss_rsae_sha384, rsa_pkcs1_sha384, rsa_pss_rsae_sha512, rsa_pkcs1_sha512]
{{- end -}}

{{/* The normalized allowlist, comma-separated: what certsvc and the path probe get. */}}
{{- define "aintercept.allowlistCSV" -}}
{{- include "aintercept.allowlist" . | fromJsonArray | join "," -}}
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
cluster, streaming (no timeout, 300 s idle), as the dedicated routes do. With
rewrite (override mode's aliases), :authority becomes that host upstream.
*/}}
{{- define "aintercept.upstreamRoutes" -}}
{{- if .ws }}
- match:
    prefix: "/"
    headers: [{ name: upgrade, string_match: { exact: websocket, ignore_case: true } }]
  route: { cluster: {{ .ws }}, timeout: 0s, idle_timeout: 300s{{ with .rewrite }}, host_rewrite_literal: {{ . | quote }}{{ end }} }
{{- end }}
- match: { prefix: "/" }
  route: { cluster: {{ .cluster }}, timeout: 0s, idle_timeout: 300s{{ with .rewrite }}, host_rewrite_literal: {{ . | quote }}{{ end }} }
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
{{- with .Values.api.mcp -}}
{{- $mcpAud := ternary .audience (splitList "," (toString .audience)) (kindIs "slice" .audience) -}}
{{- $uiAud := ternary $.Values.api.auth.audience (splitList "," (toString $.Values.api.auth.audience)) (kindIs "slice" $.Values.api.auth.audience) -}}
{{- if and .audience (not $.Values.api.auth.jwtHeader) -}}
{{- fail "api.mcp.audience is checked by the identity check: it needs api.auth (the same proxy, JWKS, header and issuer)" -}}
{{- end -}}
{{- range $mcpAud -}}
{{- if and (trim .) (has (trim .) (without (splitList "," (join "," $uiAud | replace " " "")) "")) -}}
{{- fail (printf "api.mcp.audience and api.auth.audience share %q: each lists only its own proxy application's audience (the UI's in api.auth, /mcp's in api.mcp)" (trim .)) -}}
{{- end -}}
{{- end -}}
{{- if lt (int .sqlConcurrency) 1 -}}
{{- fail "api.mcp.sqlConcurrency must be at least 1" -}}
{{- end -}}
{{- if and (not .audit.enabled) (not .audit.acknowledgeNoAudit) -}}
{{- fail "api.mcp.audit.enabled=false leaves no record of who ran what through MCP: set api.mcp.audit.acknowledgeNoAudit=true to run without it" -}}
{{- end -}}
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
{{- fail (printf "interceptor.enforce host %q has no dedicated route: the catch-all, which serves it, is observe only. Enforcing it needs a dedicated route (aintercept.dedicatedRoutes; docs/PROVIDERS.md)" .host) -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if (.Values.override | default dict).enabled -}}
{{- $_ := include "aintercept.overrideAliases" . -}}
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
observe routes. Empty when the host isn't in an enforce scope. With rewrite
(an override alias of the host), :authority becomes the host upstream.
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
  route: { cluster: {{ $root.ws }}, timeout: 0s, idle_timeout: 300s{{ with $root.rewrite }}, host_rewrite_literal: {{ . | quote }}{{ end }} }
  typed_per_filter_config:
    envoy.filters.http.ext_proc:
      "@type": type.googleapis.com/envoy.extensions.filters.http.ext_proc.v3.ExtProcPerRoute
      disabled: true
    aintercept.enforce:
      "@type": type.googleapis.com/envoy.extensions.filters.http.ext_proc.v3.ExtProcPerRoute
      overrides: {}
{{- end }}
- match: { prefix: {{ . | quote }} }
  route: { cluster: {{ $root.cluster }}, timeout: 0s, idle_timeout: 300s{{ with $root.rewrite }}, host_rewrite_literal: {{ . | quote }}{{ end }} }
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


{{/*
Override mode (docs/OVERRIDE.md): override.aliases as a JSON list of {host,
upstream, name, cluster, ws, provider}: each alias host trimmed and
lowercased, its upstream's clusters (aintercept.upstreamFor), its virtual
host's name, and the provider whose organizations gate it ("" for one that
names none). Fails with the reason on what the chart refuses: an alias that
isn't a hostname, or is an intercepted host, or is listed twice; an upstream
that isn't an interception.allowlist host; organizations and
allowAnyOrganization both or neither; an alias whose provider has no
organizations listed; a trusted proxy that isn't a CIDR.
*/}}
{{- define "aintercept.overrideAliases" -}}
{{- $o := .Values.override -}}
{{- $allow := include "aintercept.allowlist" . | fromJsonArray -}}
{{- $dedicated := include "aintercept.dedicatedUpstreams" . | fromJson -}}
{{- $orgs := $o.organizations | default dict -}}
{{- $n := 0 -}}
{{- range $p, $l := $orgs -}}
{{- if not (has $p (list "anthropic" "openai" "chatgpt")) -}}
{{- fail (printf "override.organizations.%s: the providers with organizations are anthropic, openai and chatgpt" $p) -}}
{{- end -}}
{{- $n = add $n (len ($l | default list)) -}}
{{- end -}}
{{- if and (eq (int $n) 0) (not $o.allowAnyOrganization) -}}
{{- fail "override.enabled with no override.organizations needs override.allowAnyOrganization=true: a public alias with no org gate is an open relay that records anyone's traffic. List your organizations, or set allowAnyOrganization deliberately" -}}
{{- end -}}
{{- if and (gt (int $n) 0) $o.allowAnyOrganization -}}
{{- fail "override: organizations or allowAnyOrganization, not both" -}}
{{- end -}}
{{- if not $o.aliases -}}
{{- fail "override.enabled needs override.aliases (alias host -> upstream host)" -}}
{{- end -}}
{{- range ($o.trustedProxies | default list) -}}
{{- $c := toString . -}}
{{- $bad := printf "override.trustedProxies: %q isn't a CIDR (an IPv4 address/0-32, or IPv6/0-128, e.g. 10.0.0.0/8)" $c -}}
{{- if regexMatch "^[0-9]{1,3}(\\.[0-9]{1,3}){3}/[0-9]{1,2}$" $c -}}
{{- $parts := splitList "/" $c -}}
{{- if gt (atoi (last $parts)) 32 -}}{{- fail $bad -}}{{- end -}}
{{- range splitList "." (first $parts) -}}
{{- if gt (atoi .) 255 -}}{{- fail $bad -}}{{- end -}}
{{- end -}}
{{- else if regexMatch "^[0-9a-fA-F:]*:[0-9a-fA-F:]*(:[0-9]{1,3}(\\.[0-9]{1,3}){3})?/[0-9]{1,3}$" $c -}}
{{- if gt (atoi (last (splitList "/" $c))) 128 -}}{{- fail $bad -}}{{- end -}}
{{- else -}}
{{- fail $bad -}}
{{- end -}}
{{- end -}}
{{- $port := include "aintercept.overridePort" $ | int -}}
{{- if or (lt $port 1) (gt $port 65535) (has $port (list 443 9000 9001 9901)) -}}
{{- fail (printf "override.listener.port %d: it must be 1-65535 and not a port the Envoy pod already uses (443 Envoy's interception listener, 9901 its admin, 9000 and 9001 the observer's)" $port) -}}
{{- end -}}
{{- $providers := dict "api.anthropic.com" "anthropic" "api.openai.com" "openai" "chatgpt.com" "chatgpt" -}}
{{- $out := list -}}
{{- $seen := list -}}
{{- range $o.aliases -}}
{{- $h := trim (toString .host) | lower -}}
{{- $u := trim (toString .upstream) | lower -}}
{{- if not (regexMatch "^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\\.)+[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$" $h) -}}
{{- fail (printf "override.aliases: %q isn't a hostname" $h) -}}
{{- end -}}
{{- if has $h $seen -}}
{{- fail (printf "override.aliases: %q is listed more than once" $h) -}}
{{- end -}}
{{- $seen = append $seen $h -}}
{{- $intercepted := or (has $h $allow) (hasKey $dedicated $h) -}}
{{- range $allow -}}
{{- if and (hasPrefix "*." .) (hasSuffix (trimPrefix "*" .) $h) -}}
{{- $intercepted = true -}}
{{- end -}}
{{- end -}}
{{- if $intercepted -}}
{{- fail (printf "override.aliases: %q is an intercepted host (interception.allowlist): an alias is your own hostname, mapped to one" $h) -}}
{{- end -}}
{{- if hasPrefix "*." $u -}}
{{- fail (printf "override.aliases: %q's upstream %q isn't a host: name one host the wildcard covers, and allowlist it" $h $u) -}}
{{- end -}}
{{- if not (has $u $allow) -}}
{{- fail (printf "override.aliases: %q's upstream %q isn't in interception.allowlist: an alias goes to an intercepted host's own routes" $h $u) -}}
{{- end -}}
{{- $p := get $providers $u | default "" -}}
{{- if and $p (not $o.allowAnyOrganization) (not (get $orgs $p)) -}}
{{- fail (printf "override.aliases: %q goes to %s, but override.organizations.%s is empty: every credential of it would be refused once known. List its organizations" $h $u $p) -}}
{{- end -}}
{{- $up := include "aintercept.upstreamFor" (dict "root" $ "host" $u) | fromJson -}}
{{- $out = append $out (dict "host" $h "upstream" $u "name" (printf "override_%s" (regexReplaceAll "[^a-z0-9]" $h "_")) "cluster" $up.cluster "ws" $up.ws "provider" $p) -}}
{{- end -}}
{{- toJson $out -}}
{{- end -}}

{{/*
The override listener's HTTP connection manager: (dict "root" $ "trusted"
bool). trusted: the filter chain for override.trustedProxies, whose client IP
comes from override.clientIPHeader (Envoy's original-IP detection); otherwise
the client is the connection's own address and the header is stripped before
anything reads it.

Its filters: the ingress's headers off; the org gate (an ext_proc filter that
blocks on the request headers alone and fails open; none with
allowAnyOrganization); the transparent listener's observing filter (and
enforcing one), their gRPC metadata naming the stream override's; the dynamic
forward proxy; the router. The gate's verdict reaches the call's stream in
x-aintercept-* request headers: a client's copy is stripped first, and both
are removed before upstream.
*/}}
{{/*
The id Envoy gives each request (docs/MCP.md, envoy_log and trace_call): the
first HTTP filter on every connection manager stores a random UUID
(%UNIQUE_ID%) in the request's filter state, never in a header, so the
upstream gets exactly what the client sent (a client's own x-request-id
included; generate_request_id stays off). The ext_proc filters send it to the
observer (aintercept.envoyIDAttribute), which records it on the call
(calls.envoy_id), and the access log to the observer carries it
(aintercept.observerAccessLog): the join between Envoy's line and the call.
*/}}
{{- define "aintercept.envoyIDFilter" -}}
- name: aintercept.envoy_id
  typed_config:
    "@type": type.googleapis.com/envoy.extensions.filters.http.set_filter_state.v3.Config
    on_request_headers:
      - object_key: aintercept.envoy_id
        factory_key: envoy.string
        format_string:
          text_format_source: { inline_string: "%UNIQUE_ID%" }
{{- end -}}

{{/* The ext_proc request attribute that carries the request's Envoy id (a CEL expression). */}}
{{- define "aintercept.envoyIDAttribute" -}}
"filter_state['aintercept.envoy_id']"
{{- end -}}

{{/*
A connection manager's access log to the observer in its pod (docs/MCP.md,
envoy_log), beside its stdout line: Envoy's gRPC access-log service, to the
observer cluster on localhost. Envoy buffers it (16 KiB, 1 s) and drops it
when the observer is away; a request never waits on it. The log's name is the
connection manager's stat prefix (the listener). The entry carries the
request's Envoy id and, of the headers beyond the standard fields, only the
upstream's x-envoy-upstream-service-time, which the stdout line has; the
observer keeps only the stdout line's fields. Takes the stat prefix.
*/}}
{{- define "aintercept.observerAccessLog" -}}
- name: envoy.access_loggers.http_grpc
  typed_config:
    "@type": type.googleapis.com/envoy.extensions.access_loggers.grpc.v3.HttpGrpcAccessLogConfig
    common_config:
      log_name: {{ . }}
      transport_api_version: V3
      grpc_service:
        envoy_grpc:
          cluster_name: observer
      filter_state_objects_to_log: ["aintercept.envoy_id"]
    additional_response_headers_to_log: ["x-envoy-upstream-service-time"]
{{- end -}}

{{- define "aintercept.overrideHCM" -}}
{{- $root := .root -}}
{{- $o := $root.Values.override -}}
{{- $aliases := include "aintercept.overrideAliases" $root | fromJsonArray -}}
{{- $ipHeader := $o.clientIPHeader | default "cf-connecting-ip" | lower -}}
{{- $lookup := $root.Values.observer.identityLookup | default dict -}}
{{- $wait := (hasKey $lookup "enforceMaxWaitMs" | ternary $lookup.enforceMaxWaitMs 300) | int -}}
- name: envoy.filters.network.http_connection_manager
  typed_config:
    "@type": type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager
    stat_prefix: ingress_override
    codec_type: AUTO
    generate_request_id: false
    server_header_transformation: PASS_THROUGH
    stream_idle_timeout: 300s
    # An alias's Host may carry the listener's port; the virtual hosts match
    # the bare host. Every upstream is TLS, so :scheme is https from here on.
    strip_any_host_port: true
    scheme_header_transformation: { scheme_to_overwrite: https }
    # No extended CONNECT toward clients, as on the transparent listener
    # (files/envoy.multi.yaml): WebSockets arrive over HTTP/1.1, with their key.
    upgrade_configs:
      - upgrade_type: websocket
{{- if .trusted }}
    # A trusted proxy's peer: the client is the one it names.
    use_remote_address: false
    original_ip_detection_extensions:
{{- if eq $ipHeader "x-forwarded-for" }}
      - name: envoy.extensions.http.original_ip_detection.xff
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.http.original_ip_detection.xff.v3.XffConfig
          xff_num_trusted_hops: 0
{{- else }}
      - name: envoy.extensions.http.original_ip_detection.custom_header
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.http.original_ip_detection.custom_header.v3.CustomHeaderConfig
          header_name: {{ $ipHeader | quote }}
{{- end }}
{{- else }}
    # Any other peer: the client is the connection's own address.
    use_remote_address: true
{{- end }}
    early_header_mutation_extensions:
      - name: envoy.http.early_header_mutation.header_mutation
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.http.early_header_mutation.header_mutation.v3.HeaderMutation
          mutations:
            # The gate's verdict comes only from the gate.
            - remove_on_match: { key_matcher: { prefix: "x-aintercept-" } }
{{- if not .trusted }}
            # A client IP only a trusted proxy may name.
            - remove: {{ $ipHeader | quote }}
{{- end }}
    access_log:
      - name: envoy.access_loggers.stdout
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.access_loggers.stream.v3.StdoutAccessLog
          log_format:
            text_format_source:
              inline_string: "[%START_TIME%] \"%REQ(:METHOD)% %PATH(WQ:ORIG_OR_PATH)% %PROTOCOL%\" %RESPONSE_CODE% %RESPONSE_FLAGS% %BYTES_RECEIVED% %BYTES_SENT% %DURATION% %RESP(X-ENVOY-UPSTREAM-SERVICE-TIME)% \"%DOWNSTREAM_REMOTE_ADDRESS_WITHOUT_PORT%\" \"%REQ(USER-AGENT)%\" \"%REQ(X-REQUEST-ID)%\" \"%REQ(:AUTHORITY)%\" \"%UPSTREAM_HOST%\"\n"
      {{- include "aintercept.observerAccessLog" "ingress_override" | nindent 6 }}
    http_filters:
      # The request's Envoy id, before anything else (aintercept.envoyIDFilter).
      {{- include "aintercept.envoyIDFilter" . | nindent 6 }}
      # The ingress's own headers, gone before the observer and the upstream
      # see the request (Envoy has read the client IP from them already).
      - name: aintercept.ingress_headers
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.filters.http.header_mutation.v3.HeaderMutation
          mutations:
            request_mutations:
              - remove: {{ $ipHeader | quote }}
{{- range ($o.ingressHeaders | default list) }}
{{- if ne (lower .) $ipHeader }}
              - remove: {{ lower . | quote }}
{{- end }}
{{- end }}
{{- range ($o.ingressHeaderPrefixes | default list) }}
              - remove_on_match: { key_matcher: { prefix: {{ lower . | quote }} } }
{{- end }}
{{- if not $o.allowAnyOrganization }}
      # The org gate (docs/OVERRIDE.md): request headers only, blocking, so a
      # credential from another organization is refused before the call goes
      # upstream. It waits up to observer.identityLookup.enforceMaxWaitMs for a
      # new credential's lookup, as an enforced call does; Envoy gives it that
      # plus 500 ms (at least the observing filter's 1 s) and then, like
      # observe mode, lets the call through: an observer outage never blocks
      # an alias (the call is recorded org_check: skipped when it's recorded).
      - name: aintercept.org_gate
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.filters.http.ext_proc.v3.ExternalProcessor
          failure_mode_allow: true
          message_timeout: {{ printf "%gs" (divf (max 1000 (add $wait 500)) 1000) }}
          processing_mode:
            request_header_mode: SEND
            response_header_mode: SKIP
            request_body_mode: NONE
            response_body_mode: NONE
            request_trailer_mode: SKIP
            response_trailer_mode: SKIP
          request_attributes: ["source.address", {{ include "aintercept.envoyIDAttribute" . }}]
          grpc_service:
            envoy_grpc:
              cluster_name: observer
            initial_metadata:
              - { key: x-aintercept-override, value: gate }
{{- end }}
      # The transparent listener's observing filter, its streams marked as
      # override's: the observer records each call as its upstream's.
      - name: envoy.filters.http.ext_proc
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.filters.http.ext_proc.v3.ExternalProcessor
          observability_mode: true
          failure_mode_allow: true
          processing_mode:
            request_header_mode: SEND
            response_header_mode: SEND
            request_body_mode: STREAMED
            response_body_mode: STREAMED
            request_trailer_mode: SKIP
            response_trailer_mode: SKIP
          request_attributes: ["source.address", {{ include "aintercept.envoyIDAttribute" . }}]
          response_attributes: ["response.code_details"]
          grpc_service:
            envoy_grpc:
              cluster_name: observer
            timeout: 1s
            initial_metadata:
              - { key: x-aintercept-override, value: call }
{{- if ($root.Values.interceptor | default dict).enforce }}
      # Enforce, exactly as on the transparent listener.
      - name: aintercept.enforce
        disabled: true
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.filters.http.ext_proc.v3.ExternalProcessor
          failure_mode_allow: false
          message_timeout: 30s
          processing_mode:
            request_header_mode: SEND
            response_header_mode: SEND
            request_body_mode: FULL_DUPLEX_STREAMED
            response_body_mode: FULL_DUPLEX_STREAMED
            request_trailer_mode: SEND
            response_trailer_mode: SEND
          request_attributes: ["source.address", {{ include "aintercept.envoyIDAttribute" . }}]
          response_attributes: ["response.code_details"]
          grpc_service:
            envoy_grpc:
              cluster_name: observer
            initial_metadata:
              - { key: x-aintercept-override, value: call }
{{- end }}
      - name: envoy.filters.http.dynamic_forward_proxy
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.filters.http.dynamic_forward_proxy.v3.FilterConfig
          dns_cache_config: *dfp_cache
      - name: envoy.filters.http.router
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.filters.http.router.v3.Router
          suppress_envoy_headers: true
    route_config:
      name: override_route
      response_headers_to_remove: ["alt-svc"]
      # The gate's verdict, Envoy's own forwarding headers: the provider sees
      # the request as the client sent it.
      request_headers_to_remove: ["x-aintercept-org-check", "x-aintercept-org", "x-forwarded-proto", "x-forwarded-for", "x-envoy-internal", "x-envoy-external-address"]
      virtual_hosts:
{{- range $a := $aliases }}
        # {{ $a.host }} -> {{ $a.upstream }}: the upstream's own routes and
        # clusters, :authority rewritten (the dynamic forward proxy resolves
        # the rewritten host for a catch-all upstream).
        - name: {{ $a.name }}
          domains: [{{ $a.host | quote }}]
{{- if eq $a.cluster "upstream_dynamic" }}
          typed_per_filter_config:
            envoy.filters.http.dynamic_forward_proxy:
              "@type": type.googleapis.com/envoy.extensions.filters.http.dynamic_forward_proxy.v3.PerRouteConfig
              host_rewrite_literal: {{ $a.upstream | quote }}
{{- end }}
          routes:
{{- include "aintercept.enforceRoutes" (dict "host" $a.upstream "cluster" $a.cluster "ws" $a.ws "rewrite" $a.upstream "values" $root.Values) | nindent 12 }}
            {{- include "aintercept.upstreamRoutes" (dict "cluster" $a.cluster "ws" $a.ws "rewrite" $a.upstream) | trim | nindent 12 }}
{{- end }}
        # Any other Host: Envoy's own 404, never forwarded and never observed
        # (a public listener gets scanned).
        - name: override_unknown_host
          domains: ["*"]
          typed_per_filter_config:
            envoy.filters.http.ext_proc:
              "@type": type.googleapis.com/envoy.extensions.filters.http.ext_proc.v3.ExtProcPerRoute
              disabled: true
{{- if not $o.allowAnyOrganization }}
            aintercept.org_gate:
              "@type": type.googleapis.com/envoy.extensions.filters.http.ext_proc.v3.ExtProcPerRoute
              disabled: true
{{- end }}
          routes:
            - match: { prefix: "/" }
              direct_response: { status: 404 }
{{- end -}}


{{/* The override listener's port (override.listener.port, default 8080). */}}
{{- define "aintercept.overridePort" -}}
{{- ((.Values.override | default dict).listener | default dict).port | default 8080 | int -}}
{{- end -}}

{{/* The override listener's TLS Secret ("": plain HTTP; a missing tls block is plain). */}}
{{- define "aintercept.overrideTLSSecret" -}}
{{- (((.Values.override | default dict).listener | default dict).tls | default dict).secretName | default "" -}}
{{- end -}}
