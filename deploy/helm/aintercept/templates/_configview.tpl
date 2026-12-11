{{- /*
The configuration view (docs/MCP.md, `config`; issue #148): the settings in
force that decide what gets logged and how to read it, as JSON. The ConfigMap
aintercept-config-view (configview.yaml) holds it; the API's MCP `config` tool
returns it and the workers record each change of it in config_history.

The test for every field: does it change what data exists, or how the data
should be read? If yes, it's here. If not, it's in aintercept.configViewExcluded
with the reason. Deny by default: this helper lists every exposed field, and
TestConfigViewCoversEveryValue fails on a values.yaml key that's in neither
list. Never a secret: where a secret's presence matters, only a boolean
(TestConfigViewHoldsNoSecret). Effective values: the defaults the components
apply are filled in, and the allowlist is normalised as Envoy serves it.
*/ -}}
{{- define "aintercept.configView" -}}
{{- $v := .Values -}}
{{- $allow := include "aintercept.allowlist" . | fromJsonArray -}}
{{- $dedicated := include "aintercept.dedicatedUpstreams" . | fromJson -}}
{{- $catchall := include "aintercept.catchallHosts" . | fromJsonArray -}}
{{- $probe := $v.observer.pathProbe | default dict -}}
{{- $probeTargets := dict -}}
{{- range ($probe.targets | default list) -}}
{{- $kv := splitn "=" 2 . -}}
{{- if $kv._1 -}}{{- $_ := set $probeTargets (trim $kv._0) (trim $kv._1) -}}{{- end -}}
{{- end -}}
{{- $ic := $v.interceptor | default dict -}}
{{- $enforce := $ic.enforce | default list -}}
{{- /* a. What is intercepted: each host's route, probe and enforce scope. */ -}}
{{- $hosts := list -}}
{{- range $h := $allow -}}
{{- $route := ternary "dedicated" "catchall" (hasKey $dedicated $h) -}}
{{- $p := dict "mode" "off" -}}
{{- if $probe.enabled -}}
{{- if hasKey $probeTargets $h -}}
{{- $p = dict "mode" "http" "target" (get $probeTargets $h) -}}
{{- else if hasPrefix "*." $h -}}
{{- $p = dict "mode" "none" -}}
{{- else if has $h $catchall -}}
{{- $p = dict "mode" "tls" -}}
{{- else -}}
{{- $p = dict "mode" "http" "target" (printf "%s/" $h) -}}
{{- end -}}
{{- end -}}
{{- $paths := list -}}
{{- range $enforce -}}
{{- if eq .host $h -}}{{- $paths = concat $paths (.paths | default (list "/")) -}}{{- end -}}
{{- end -}}
{{- $hosts = append $hosts (dict "host" $h "route" $route "probe" $p "enforce" (ternary (dict "paths" $paths) false (gt (len $paths) 0))) -}}
{{- end -}}
{{- $removed := list -}}
{{- range include "aintercept.dedicatedRoutes" . | fromJsonArray -}}
{{- if not (has .host $allow) -}}{{- $removed = append $removed .host -}}{{- end -}}
{{- end -}}
{{- $o := $v.override | default dict -}}
{{- $override := dict "enabled" (eq (toString $o.enabled) "true") -}}
{{- if $o.enabled -}}
{{- $aliases := list -}}
{{- range include "aintercept.overrideAliases" . | fromJsonArray -}}
{{- $aliases = append $aliases (dict "host" .host "upstream" .upstream) -}}
{{- end -}}
{{- $orgs := $o.organizations | default dict -}}
{{- $_ := set $override "aliases" $aliases -}}
{{- $_ := set $override "organizations" (dict "anthropic" ($orgs.anthropic | default list) "openai" ($orgs.openai | default list) "chatgpt" ($orgs.chatgpt | default list)) -}}
{{- $_ := set $override "allowAnyOrganization" (eq (toString $o.allowAnyOrganization) "true") -}}
{{- $_ := set $override "trustedProxies" ($o.trustedProxies | default list) -}}
{{- $_ := set $override "clientIPHeader" ($o.clientIPHeader | default "") -}}
{{- $_ := set $override "ingressHeaders" ($o.ingressHeaders | default list) -}}
{{- $_ := set $override "ingressHeaderPrefixes" ($o.ingressHeaderPrefixes | default list) -}}
{{- end -}}
{{- /* b. What is recorded. */ -}}
{{- $sampling := $v.observer.schemaSampling | default dict -}}
{{- $raw := $v.observer.rawFiles | default dict -}}
{{- $limits := $v.observer.limits | default dict -}}
{{- $r := $v.retention | default dict -}}
{{- $recorded := dict
  "interceptionMode" (include "aintercept.interceptionMode" .)
  "bodyBufferBytes" ($v.observer.bufferSize | int64)
  "schemaSampling" (dict
    "enabled" (not (and (hasKey $sampling "enabled") (not $sampling.enabled)))
    "samplesPerMinute" ($sampling.samplesPerMinute | default 120 | int64))
  "rawFiles" (dict
    "written" true
    "flushBytes" ($raw.flushBytes | default 8388608 | int64)
    "flushSeconds" ($raw.flushSeconds | default 30 | int64)
    "uploadEverySeconds" ($v.objectStore.maxAgeSeconds | default 10 | int64))
  "spoolMaxBytes" (include "aintercept.spoolMaxBytes" . | int64)
  "memoryBudget" ($v.observer.memoryBudget | default "")
  "limits" (dict
    "toolNameBytes" ($limits.toolNameBytes | default 256 | int64)
    "tools" ($limits.tools | default 1024 | int64)
    "toolListBytes" ($limits.toolListBytes | default 65536 | int64)
    "headerValueBytes" ($limits.headerValueBytes | default 8192 | int64)
    "textBytes" ($limits.textBytes | default 4096 | int64))
  "retention" (dict
    "days" ($r.days | int64)
    "chatterDays" ($r.chatterDays | default 0 | int64)
    "chatterKinds" ($r.chatterKinds | default (list "analytics" "session" "config" "catalog" "metrics" "flags" "usage" "infra"))
    "configHistory" "never pruned")
  "clientIPHeaders" ($v.observer.clientIPHeaders | default list)
  "proxyProtocol" (eq (toString (($v.envoy | default dict).proxyProtocol | default dict).enabled) "true")
-}}
{{- /* c. How identity is resolved. */ -}}
{{- $lookup := $v.observer.identityLookup | default dict -}}
{{- $cache := $v.observer.identityCache | default dict -}}
{{- $anthropicDir := ($v.observer.identityDirectory | default dict).anthropic | default dict -}}
{{- $identity := dict
  "lookup" (dict
    "enabled" (ne (toString $lookup.enabled) "false")
    "providers" ($lookup.providers | default list)
    "maxWaitMs" ((hasKey $lookup "maxWaitMs" | ternary $lookup.maxWaitMs 300) | int64)
    "enforceMaxWaitMs" ((hasKey $lookup "enforceMaxWaitMs" | ternary $lookup.enforceMaxWaitMs 300) | int64)
    "timeoutMs" ($lookup.timeoutMs | default 2000 | int64)
    "maxInFlight" ($lookup.maxInFlight | default 8 | int64)
    "ratePerSecond" ($lookup.ratePerSecond | default 5)
    "burst" ($lookup.burst | default 20 | int64))
  "cache" (dict
    "maxEntries" ($cache.maxEntries | default 100000 | int64)
    "ttl" ($cache.ttl | default "24h")
    "negativeTtl" ($cache.negativeTtl | default "1h")
    "errorTtl" ($cache.errorTtl | default "60s"))
  "directory" (dict "anthropic" (dict
    "configured" (not (empty $anthropicDir.adminKeySecret))
    "interval" ($anthropicDir.interval | default "15m")))
  "keyHashSalt" (dict "configured" (not (empty (or $v.observer.keyHashSalt $v.observer.keyHashSaltSecret $v.observer.keyHashSaltSecretsManagerId))))
-}}
{{- /* d. What the Interceptor does. */ -}}
{{- $sat := $ic.serviceAccountToken | default dict -}}
{{- $interceptor := dict "configured" (not (empty $ic.endpoint)) -}}
{{- if $ic.endpoint -}}
{{- $scopes := list -}}
{{- range $enforce -}}{{- $scopes = append $scopes (dict "host" .host "paths" (.paths | default (list "/"))) -}}{{- end -}}
{{- $interceptor = merge $interceptor (dict
  "tls" (eq (toString ($ic.tls | default dict).enabled) "true")
  "auth" (ternary "token" (ternary "serviceAccountToken" "none" (eq (toString $sat.enabled) "true")) (not (empty $ic.tokenSecret)))
  "enforce" $scopes
  "observeElsewhere" true
  "content" (eq (toString $ic.content) "true")
  "turns" (eq (toString $ic.turns) "true")
  "inlineLimitBytes" ($ic.inlineLimitBytes | default 65536 | int64)
  "deadlineMs" ($ic.deadlineMs | int64)
  "onError" ($ic.onError | default "deny")
  "holdTimeoutSeconds" ($ic.holdTimeoutSeconds | default 60 | int64)) -}}
{{- end -}}
{{- /* e. The pipeline. */ -}}
{{- $w := $v.worker | default dict -}}
{{- $wa := $w.autoscaling | default dict -}}
{{- $pipeline := dict
  "worker" (dict
    "enabled" (eq (toString $w.enabled) "true")
    "loaders" ($w.loaders | int64)
    "refreshers" ($w.refreshers | int64)
    "listSeconds" ($w.listSeconds | int64)
    "rawFileMB" ($w.rawFileMB | default 128 | int64)
    "schemaReset" (eq (toString $w.schemaReset) "true")
    "autoscaling" (dict
      "keda" (eq (toString $wa.keda) "true")
      "minReplicas" ($wa.minReplicas | int64)
      "maxReplicas" ($wa.maxReplicas | int64)
      "lagTargetSeconds" ($wa.lagTargetSeconds | int64)))
  "api" (dict
    "enabled" (eq (toString $v.api.enabled) "true")
    "mcp" (dict
      "enabled" (eq (toString $v.api.mcp.enabled) "true")
      "ownAudience" (not (empty $v.api.mcp.audience))
      "sqlConcurrency" ($v.api.mcp.sqlConcurrency | int64)
      "audit" (dict
        "enabled" (eq (toString $v.api.mcp.audit.enabled) "true")
        "failClosed" (eq (toString $v.api.mcp.audit.failClosed) "true"))))
  "pathProbe" (dict
    "enabled" (eq (toString $probe.enabled) "true")
    "interval" ($probe.interval | default "15s")
    "minLeafValidity" ($probe.minLeafValidity | default "30m"))
-}}
{{- toJson (dict
  "release" .Chart.AppVersion
  "chart" .Chart.Version
  "intercepted" (dict "allowlist" $hosts "removed_builtin" $removed "override" $override)
  "recorded" $recorded
  "identity" $identity
  "interceptor" $interceptor
  "pipeline" $pipeline
) -}}
{{- end -}}

{{- /*
The values.yaml keys the view exposes (as themselves, a default filled in, or a
boolean for a secret's presence), and the ones it leaves out, each with the
reason. Every top-level key, and every second-level key of a map, is in one of
the two (TestConfigViewCoversEveryValue).
*/ -}}
{{- define "aintercept.configViewCoverage" -}}
{{- $infra := "infrastructure: how it runs, not what's logged or how to read it" -}}
{{- $secret := "a secret, or where one is kept" -}}
{{- toJson (dict
  "exposed" (list
    "interceptionMode"
    "interceptor.endpoint" "interceptor.inlineLimitBytes" "interceptor.content" "interceptor.turns"
    "interceptor.deadlineMs" "interceptor.onError" "interceptor.holdTimeoutSeconds" "interceptor.enforce"
    "interceptor.tls" "interceptor.tokenSecret" "interceptor.serviceAccountToken"
    "interception.allowlist"
    "override.enabled" "override.aliases" "override.organizations" "override.allowAnyOrganization"
    "override.trustedProxies" "override.clientIPHeader" "override.ingressHeaders" "override.ingressHeaderPrefixes"
    "objectStore.maxAgeSeconds"
    "worker.enabled" "worker.loaders" "worker.refreshers" "worker.listSeconds" "worker.rawFileMB"
    "worker.schemaReset" "worker.autoscaling"
    "retention.days" "retention.chatterDays" "retention.chatterKinds"
    "api.enabled" "api.mcp"
    "observer.bufferSize" "observer.spool" "observer.rawFiles" "observer.schemaSampling" "observer.clientIPHeaders"
    "observer.keyHashSaltSecretsManagerId" "observer.keyHashSalt" "observer.keyHashSaltSecret"
    "observer.identityLookup" "observer.identityCache" "observer.identityDirectory" "observer.memoryBudget"
    "observer.limits" "observer.pathProbe"
    "envoy.proxyProtocol"
  )
  "excluded" (dict
    "cloud" $infra
    "networkPolicy.enabled" $infra "networkPolicy.kedaNamespace" $infra
    "images.envoy" "the image refs in force are config_history's columns and the workloads tool's"
    "images.aintercept" "the image refs in force are config_history's columns and the workloads tool's"
    "images.postgres" "the image refs in force are config_history's columns and the workloads tool's"
    "images.api" "the image refs in force are config_history's columns and the workloads tool's"
    "imagePullSecret" $secret
    "interception.leafTTL" $infra "interception.renewScanInterval" $infra
    "interception.caSecretName" $secret "interception.requireNameConstraints" $infra
    "override.listener" $infra "override.service" $infra
    "objectStore.bucket" $infra "objectStore.prefix" $infra "objectStore.region" $infra
    "objectStore.endpoint" $infra "objectStore.forcePathStyle" $infra
    "objectStore.existingSecret" $secret "objectStore.accessKeyId" $secret "objectStore.secretAccessKey" $secret
    "worker.serviceAccount" $infra "worker.podAnnotations" $infra "worker.nodeSelector" $infra
    "worker.tolerations" $infra "worker.affinity" $infra "worker.topologySpreadConstraints" $infra
    "worker.podDisruptionBudget" $infra "worker.resources" $infra
    "postgres.existingSecret" $secret "postgres.secretVersion" $secret "postgres.caConfigMap" $infra
    "postgres.inCluster" $infra
    "api.serviceAccount" $infra "api.podAnnotations" $infra "api.nodeSelector" $infra "api.tolerations" $infra
    "api.affinity" $infra "api.topologySpreadConstraints" $infra "api.podDisruptionBudget" $infra
    "api.resources" $infra "api.stateless" $infra "api.service" $infra "api.networkPolicy" $infra
    "api.httpRoute" $infra "api.auth" "who may read the API: access control, not the data"
    "observer.flushSeconds" $infra "observer.terminationGracePeriodSeconds" $infra "observer.logLevel" $infra
    "observer.resources" $infra "observer.serviceAccount" $infra
    "envoy.nodeSelector" $infra "envoy.tolerations" $infra "envoy.affinity" $infra
    "envoy.topologySpreadConstraints" $infra "envoy.podDisruptionBudget" $infra "envoy.resources" $infra
    "envoy.drain" $infra "envoy.autoscaling" $infra "envoy.upstreamDnsResolvers" $infra "envoy.service" $infra
    "certsvc.replicas" $infra "certsvc.nodeSelector" $infra "certsvc.tolerations" $infra "certsvc.affinity" $infra
    "certsvc.topologySpreadConstraints" $infra "certsvc.podDisruptionBudget" $infra "certsvc.kms" $secret
    "certsvc.serviceAccount" $infra "certsvc.resources" $infra
  )
) -}}
{{- end -}}
