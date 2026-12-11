{{- /*
The observer container and its volumes, part of the Envoy pod: each ingress pod
is the whole ingest stack, Envoy and the observer together, scaled as one
(docs/PIPELINE.md §1).
*/ -}}
{{- define "aintercept.spoolMaxBytes" -}}
{{- $spool := .Values.observer.spool | default dict -}}
{{- if $spool.maxBytes -}}{{ int64 $spool.maxBytes }}{{- else -}}{{ int64 ($spool.maxBytesDefault | default 9663676416) }}{{- end -}}
{{- end -}}

{{/*
Whether the chart keeps the salt in its own Secret (aintercept-key-hash-salt):
a literal observer.keyHashSalt, with neither the Secrets Manager id nor
keyHashSaltSecret (which take precedence) set. "true" or "".
*/}}
{{- define "aintercept.chartSaltSecret" -}}
{{- if and .Values.observer.keyHashSalt (not .Values.observer.keyHashSaltSecretsManagerId) (not .Values.observer.keyHashSaltSecret) -}}true{{- end -}}
{{- end -}}

{{- define "aintercept.observerContainer" -}}
- name: observer
  image: {{ include "aintercept.ainterceptImage" . }}
  imagePullPolicy: {{ .Values.images.aintercept.pullPolicy }}
  args: ["observer"]
  env:
    # ext_proc from the Envoy container in this pod, over localhost only.
    - { name: OBSERVER_GRPC_LISTEN, value: "127.0.0.1:9000" }
    - { name: OBSERVER_HTTP_LISTEN, value: "0.0.0.0:9001" }
    - { name: OBSERVER_BUFFER_SIZE, value: {{ .Values.observer.bufferSize | quote }} }
    - { name: OBSERVER_LOG_LEVEL, value: {{ .Values.observer.logLevel | default "info" | quote }} }
    # The preStop hook orders shutdown (Envoy exits first), so no delay.
    - { name: OBSERVER_SHUTDOWN_DELAY_SECONDS, value: "0" }
    # ── The writer's spool (docs/PIPELINE.md §2.1) ──
    - { name: OBSERVER_SPOOL_DIR, value: /spool }
    - { name: OBSERVER_SPOOL_MAX_BYTES, value: {{ include "aintercept.spoolMaxBytes" . | quote }} }
    # The raw files (docs/PIPELINE.md §2.1). Ingest has no Postgres: the workers
    # list the files it writes to the bucket.
    - { name: OBSERVER_RAW_FLUSH_BYTES, value: {{ .Values.observer.rawFiles.flushBytes | int | quote }} }
    - { name: OBSERVER_RAW_FLUSH_SECONDS, value: {{ .Values.observer.rawFiles.flushSeconds | int | quote }} }
    - { name: OBSERVER_CLIENT_IP_HEADERS, value: {{ .Values.observer.clientIPHeaders | default list | join "," | quote }} }
    {{- $override := .Values.override | default dict }}
    {{- if $override.enabled }}
    # ── Override mode (docs/OVERRIDE.md): the aliases and the org gate ──
    {{- $aliases := list }}
    {{- range include "aintercept.overrideAliases" . | fromJsonArray }}
    {{- $aliases = append $aliases (printf "%s=%s" .host .upstream) }}
    {{- end }}
    {{- $orgs := $override.organizations | default dict }}
    - { name: OBSERVER_OVERRIDE_ALIASES, value: {{ join "," $aliases | quote }} }
    - { name: OBSERVER_OVERRIDE_ORGANIZATIONS_ANTHROPIC, value: {{ $orgs.anthropic | default list | join "," | quote }} }
    - { name: OBSERVER_OVERRIDE_ORGANIZATIONS_OPENAI, value: {{ $orgs.openai | default list | join "," | quote }} }
    - { name: OBSERVER_OVERRIDE_ORGANIZATIONS_CHATGPT, value: {{ $orgs.chatgpt | default list | join "," | quote }} }
    - { name: OBSERVER_OVERRIDE_ALLOW_ANY_ORGANIZATION, value: {{ $override.allowAnyOrganization | default false | toString | quote }} }
    {{- end }}
    - name: OBSERVER_INSTANCE
      valueFrom:
        fieldRef: { fieldPath: metadata.name }
    {{- if .Values.observer.keyHashSaltSecretsManagerId }}
    # Read from AWS Secrets Manager at startup (Pod Identity / IRSA creds).
    - { name: OBSERVER_KEY_HASH_SALT_SECRET_ID, value: {{ .Values.observer.keyHashSaltSecretsManagerId | quote }} }
    {{- else if .Values.observer.keyHashSaltSecret }}
    - name: OBSERVER_KEY_HASH_SALT
      valueFrom:
        secretKeyRef: { name: {{ .Values.observer.keyHashSaltSecret }}, key: salt }
    {{- else if .Values.observer.keyHashSalt }}
    # A literal salt, from the chart's Secret (keyhashsalt-secret.yaml): never in the pod spec.
    - name: OBSERVER_KEY_HASH_SALT
      valueFrom:
        secretKeyRef: { name: aintercept-key-hash-salt, key: salt }
    {{- end }}
    # ── Object store sink ──
    - { name: OBSERVER_S3_BUCKET, value: {{ .Values.objectStore.bucket | quote }} }
    - { name: OBSERVER_S3_PREFIX, value: {{ .Values.objectStore.prefix | quote }} }
    - { name: INTERCEPTION_MODE, value: {{ include "aintercept.interceptionMode" . | quote }} }
    {{- with .Values.interceptor }}
    {{- if .endpoint }}
    # ── Interceptor (docs/INTERCEPTOR.md) ──
    - { name: INTERCEPTOR_ENDPOINT, value: {{ .endpoint | quote }} }
    - { name: INTERCEPTOR_INLINE_LIMIT_BYTES, value: {{ .inlineLimitBytes | default 65536 | int | toString | quote }} }
    - { name: INTERCEPTOR_CONTENT, value: {{ .content | toString | quote }} }
    - { name: INTERCEPTOR_TURNS, value: {{ .turns | default false | toString | quote }} }
    - { name: INTERCEPTOR_DEADLINE_MS, value: {{ .deadlineMs | toString | quote }} }
    - { name: INTERCEPTOR_ON_ERROR, value: {{ .onError | quote }} }
    - { name: INTERCEPTOR_HOLD_TIMEOUT_SECONDS, value: {{ .holdTimeoutSeconds | default 60 | int | toString | quote }} }
    {{- if .tls.enabled }}
    - { name: INTERCEPTOR_TLS, value: "true" }
    {{- if .tls.serverName }}
    - { name: INTERCEPTOR_TLS_SERVER_NAME, value: {{ .tls.serverName | quote }} }
    {{- end }}
    {{- if and .tls.secretName .tls.ca }}
    - { name: INTERCEPTOR_TLS_CA_FILE, value: /etc/aintercept/interceptor-tls/ca.crt }
    {{- end }}
    {{- if and .tls.secretName .tls.clientCert }}
    - { name: INTERCEPTOR_TLS_CERT_FILE, value: /etc/aintercept/interceptor-tls/tls.crt }
    - { name: INTERCEPTOR_TLS_KEY_FILE, value: /etc/aintercept/interceptor-tls/tls.key }
    {{- end }}
    {{- end }}
    {{- if .tokenSecret }}
    - name: INTERCEPTOR_TOKEN
      valueFrom:
        secretKeyRef: { name: {{ .tokenSecret }}, key: token }
    {{- end }}
    {{- if (.serviceAccountToken | default dict).enabled }}
    - { name: INTERCEPTOR_TOKEN_FILE, value: /var/run/secrets/aintercept/interceptor/token }
    {{- end }}
    {{- end }}
    {{- end }}
    - { name: OBSERVER_S3_REGION, value: {{ .Values.objectStore.region | quote }} }
    - { name: OBSERVER_S3_MAX_AGE_SECONDS, value: {{ .Values.objectStore.maxAgeSeconds | quote }} }
    {{- if .Values.objectStore.endpoint }}
    - { name: OBSERVER_S3_ENDPOINT, value: {{ .Values.objectStore.endpoint | quote }} }
    {{- end }}
    {{- if .Values.objectStore.forcePathStyle }}
    - { name: OBSERVER_S3_FORCE_PATH_STYLE, value: "true" }
    {{- end }}
    # ── Unrecognized-shape sampling (structure-only; same bucket, schema-samples/ prefix) ──
    {{- $sampling := .Values.observer.schemaSampling | default dict }}
    {{- if and (hasKey $sampling "enabled") (not $sampling.enabled) }}
    - { name: OBSERVER_SCHEMA_SAMPLING, value: "false" }
    {{- end }}
    - { name: OBSERVER_SCHEMA_SAMPLES_PER_MINUTE, value: {{ $sampling.samplesPerMinute | default 120 | quote }} }
    {{- if eq .Values.cloud "digitalocean" }}
    # Static Spaces credentials (DO has no IRSA). Sourced from a Secret.
    - name: OBSERVER_S3_ACCESS_KEY_ID
      valueFrom:
        secretKeyRef: { name: {{ include "aintercept.objectStoreSecret" . }}, key: accessKeyId }
    - name: OBSERVER_S3_SECRET_ACCESS_KEY
      valueFrom:
        secretKeyRef: { name: {{ include "aintercept.objectStoreSecret" . }}, key: secretAccessKey }
    {{- end }}
    # ── Identity (docs/PROVIDERS.md, "Identity") ──
    {{- $lookup := .Values.observer.identityLookup | default dict }}
    {{- $idCache := .Values.observer.identityCache | default dict }}
    - { name: OBSERVER_IDENTITY_LOOKUP, value: {{ ternary "false" "true" (eq (toString $lookup.enabled) "false") | quote }} }
    - { name: OBSERVER_IDENTITY_LOOKUP_PROVIDERS, value: {{ $lookup.providers | default list | join "," | quote }} }
    - { name: OBSERVER_IDENTITY_MAX_WAIT_MS, value: {{ (hasKey $lookup "maxWaitMs" | ternary $lookup.maxWaitMs 300) | int | toString | quote }} }
    - { name: OBSERVER_IDENTITY_ENFORCE_MAX_WAIT_MS, value: {{ (hasKey $lookup "enforceMaxWaitMs" | ternary $lookup.enforceMaxWaitMs 300) | int | toString | quote }} }
    - { name: OBSERVER_IDENTITY_LOOKUP_TIMEOUT_MS, value: {{ $lookup.timeoutMs | default 2000 | int | toString | quote }} }
    - { name: OBSERVER_IDENTITY_LOOKUP_MAX_IN_FLIGHT, value: {{ $lookup.maxInFlight | default 8 | int | toString | quote }} }
    - { name: OBSERVER_IDENTITY_LOOKUP_RATE_PER_SECOND, value: {{ $lookup.ratePerSecond | default 5 | toString | quote }} }
    - { name: OBSERVER_IDENTITY_LOOKUP_BURST, value: {{ $lookup.burst | default 20 | int | toString | quote }} }
    {{- $overrideLookup := $lookup.override | default dict }}
    - { name: OBSERVER_IDENTITY_OVERRIDE_LOOKUP_MAX_IN_FLIGHT, value: {{ $overrideLookup.maxInFlight | default 2 | int | toString | quote }} }
    - { name: OBSERVER_IDENTITY_OVERRIDE_LOOKUP_RATE_PER_SECOND, value: {{ $overrideLookup.ratePerSecond | default 1 | toString | quote }} }
    - { name: OBSERVER_IDENTITY_OVERRIDE_LOOKUP_BURST, value: {{ $overrideLookup.burst | default 5 | int | toString | quote }} }
    - { name: OBSERVER_IDENTITY_OVERRIDE_CACHE_MAX_ENTRIES, value: {{ $overrideLookup.maxEntries | default 10000 | int | toString | quote }} }
    - { name: OBSERVER_IDENTITY_CACHE_MAX_ENTRIES, value: {{ $idCache.maxEntries | default 100000 | int | toString | quote }} }
    - { name: OBSERVER_IDENTITY_CACHE_TTL, value: {{ $idCache.ttl | default "24h" | quote }} }
    - { name: OBSERVER_IDENTITY_CACHE_NEGATIVE_TTL, value: {{ $idCache.negativeTtl | default "1h" | quote }} }
    - { name: OBSERVER_IDENTITY_CACHE_ERROR_TTL, value: {{ $idCache.errorTtl | default "60s" | quote }} }
    {{- $anthropicDir := (.Values.observer.identityDirectory | default dict).anthropic | default dict }}
    {{- if $anthropicDir.adminKeySecret }}
    - name: OBSERVER_IDENTITY_ANTHROPIC_ADMIN_KEY
      valueFrom:
        secretKeyRef: { name: {{ $anthropicDir.adminKeySecret }}, key: adminKey }
    - { name: OBSERVER_IDENTITY_DIRECTORY_INTERVAL, value: {{ $anthropicDir.interval | default "15m" | quote }} }
    {{- end }}
    {{- with .Values.observer.memoryBudget }}
    - { name: OBSERVER_MEMORY_BUDGET, value: {{ . | quote }} }
    {{- end }}
    # ── Caps on recorded values (events.Limits) ──
    {{- $limits := .Values.observer.limits | default dict }}
    - { name: OBSERVER_LIMIT_TOOL_NAME_BYTES, value: {{ $limits.toolNameBytes | default 256 | int | toString | quote }} }
    - { name: OBSERVER_LIMIT_TOOLS, value: {{ $limits.tools | default 1024 | int | toString | quote }} }
    - { name: OBSERVER_LIMIT_TOOL_LIST_BYTES, value: {{ $limits.toolListBytes | default 65536 | int | toString | quote }} }
    - { name: OBSERVER_LIMIT_HEADER_VALUE_BYTES, value: {{ $limits.headerValueBytes | default 8192 | int | toString | quote }} }
    - { name: OBSERVER_LIMIT_TEXT_BYTES, value: {{ $limits.textBytes | default 4096 | int | toString | quote }} }
    {{- $probe := .Values.observer.pathProbe | default dict }}
    {{- if $probe.enabled }}
    # ── Interception-path health check (/healthz/path) ──
    - { name: OBSERVER_PROBE_HOSTS, value: {{ include "aintercept.allowlistCSV" . | quote }} }
    # The hosts the catch-all serves: probed with the TLS handshake only,
    # unless pathProbe.targets names them.
    - { name: OBSERVER_PROBE_TLS_ONLY, value: {{ include "aintercept.catchallHosts" . | fromJsonArray | join "," | quote }} }
    - { name: OBSERVER_PROBE_TARGET, value: {{ $probe.target | default "envoy:443" | quote }} }
    - { name: OBSERVER_PROBE_TARGETS, value: {{ join "," $probe.targets | quote }} }
    - { name: OBSERVER_PROBE_INTERVAL, value: {{ $probe.interval | default "15s" | quote }} }
    - { name: OBSERVER_PROBE_MIN_LEAF_VALIDITY, value: {{ $probe.minLeafValidity | default "30m" | quote }} }
    - { name: OBSERVER_PROBE_ROOTS, value: "/etc/aintercept/ca/ca-chain.crt" }
    {{- end }}
  ports:
    - { name: observer-http, containerPort: 9001 }
  lifecycle:
    # Returns once Envoy (this pod's other container) has exited, so the
    # observer records every stream Envoy serves while draining and only
    # then gets SIGTERM: GracefulStop, drain, flush the writer, exit.
    preStop:
      httpGet: { path: /prestop, port: 9001 }
  readinessProbe:
    httpGet: { path: /healthz/ready, port: 9001 }
    initialDelaySeconds: 2
    periodSeconds: 5
  livenessProbe:
    httpGet: { path: /healthz, port: 9001 }
    initialDelaySeconds: 5
    periodSeconds: 10
  resources:
    {{- toYaml .Values.observer.resources | nindent 12 }}
  securityContext:
    runAsUser: 65532
    runAsGroup: 65532
    allowPrivilegeEscalation: false
    readOnlyRootFilesystem: true
    capabilities: { drop: ["ALL"] }
  volumeMounts:
    - { name: spool, mountPath: /spool }
    {{- if $probe.enabled }}
    - { name: ca-chain, mountPath: /etc/aintercept/ca, readOnly: true }
    {{- end }}
    {{- $icTLS := and .Values.interceptor.endpoint .Values.interceptor.tls.enabled .Values.interceptor.tls.secretName }}
    {{- if $icTLS }}
    - { name: interceptor-tls, mountPath: /etc/aintercept/interceptor-tls, readOnly: true }
    {{- end }}
    {{- if and .Values.interceptor.endpoint (.Values.interceptor.serviceAccountToken | default dict).enabled }}
    - { name: interceptor-token, mountPath: /var/run/secrets/aintercept/interceptor, readOnly: true }
    {{- end }}
{{- end -}}

{{- define "aintercept.observerVolumes" -}}
{{- $probe := .Values.observer.pathProbe | default dict }}
{{- $icTLS := and .Values.interceptor.endpoint .Values.interceptor.tls.enabled .Values.interceptor.tls.secretName }}
# The writer's spool: sealed files wait here until they're uploaded. It
# outlives container restarts (an OOM or crash), so the restarted observer
# uploads what the last one sealed.
- name: spool
  emptyDir:
    sizeLimit: {{ (.Values.observer.spool | default dict).sizeLimit | default "10Gi" }}
{{- if $probe.enabled }}
# Only the public chain is projected; the intermediate key in the same Secret
# is never mounted into the observer.
- name: ca-chain
  secret:
    secretName: {{ .Values.interception.caSecretName }}
    items:
      - { key: ca-chain.crt, path: ca-chain.crt }
{{- end }}
{{- if $icTLS }}
- name: interceptor-tls
  secret:
    secretName: {{ .Values.interceptor.tls.secretName }}
{{- end }}
{{- $sat := .Values.interceptor.serviceAccountToken | default dict }}
{{- if and .Values.interceptor.endpoint $sat.enabled }}
# The observer's service-account token for the Interceptor, scoped to its
# audience; the kubelet rewrites it before it expires and the observer re-reads
# it (INTERCEPTOR_TOKEN_FILE). Separate from, and narrower than, the API token.
- name: interceptor-token
  projected:
    sources:
      - serviceAccountToken:
          path: token
          audience: {{ $sat.audience | quote }}
          expirationSeconds: {{ $sat.expirationSeconds | default 600 | int }}
{{- end }}
{{- end -}}
