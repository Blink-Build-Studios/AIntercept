package chart

import (
	"slices"
	"strings"
	"testing"
)

// Envoy's id for each request and its access log to the observer (docs/MCP.md,
// envoy_log and trace_call): on every HTTP connection manager, the transparent
// listener's and each of the override listener's filter chains.

// The stdout access log, unchanged: the same line kubectl logs has always shown.
const (
	stdoutTransparent = "[%START_TIME%] \"%REQ(:METHOD)% %PATH(WQ:ORIG_OR_PATH)% %PROTOCOL%\" %RESPONSE_CODE% %RESPONSE_FLAGS% %BYTES_RECEIVED% %BYTES_SENT% %DURATION% %RESP(X-ENVOY-UPSTREAM-SERVICE-TIME)% \"%REQ(X-FORWARDED-FOR)%\" \"%REQ(USER-AGENT)%\" \"%REQ(X-REQUEST-ID)%\" \"%REQ(:AUTHORITY)%\" \"%UPSTREAM_HOST%\"\n"
	stdoutOverride    = "[%START_TIME%] \"%REQ(:METHOD)% %PATH(WQ:ORIG_OR_PATH)% %PROTOCOL%\" %RESPONSE_CODE% %RESPONSE_FLAGS% %BYTES_RECEIVED% %BYTES_SENT% %DURATION% %RESP(X-ENVOY-UPSTREAM-SERVICE-TIME)% \"%DOWNSTREAM_REMOTE_ADDRESS_WITHOUT_PORT%\" \"%REQ(USER-AGENT)%\" \"%REQ(X-REQUEST-ID)%\" \"%REQ(:AUTHORITY)%\" \"%UPSTREAM_HOST%\"\n"
)

// hcms is every HTTP connection manager in a config rendered with override
// (with a trusted proxy, so two filter chains) and enforce on, by stat prefix
// and chain, with the stdout format each must keep.
func hcms(t *testing.T) map[string]struct {
	hcm    any
	stdout string
} {
	t.Helper()
	cfg := envoyConfig(t, overrideSet(t, "override.trustedProxies[0]=10.0.0.0/8", "interceptor.endpoint=ic:9100",
		"interceptor.enforce[0].host=api.anthropic.com", "interceptor.enforce[0].paths[0]=/v1/messages")...)
	l := overrideListener(cfg)
	return map[string]struct {
		hcm    any
		stdout string
	}{
		"transparent":        {httpConnectionManager(cfg), stdoutTransparent},
		"override/trusted":   {overrideHCM(t, l, 0), stdoutOverride},
		"override/untrusted": {overrideHCM(t, l, 1), stdoutOverride},
	}
}

// Every request gets an id from Envoy before any other filter runs: a random
// UUID (%UNIQUE_ID%) in Envoy's filter state, never a header. Envoy still
// generates no x-request-id, and nothing adds a header: the upstream gets
// exactly what the client sent, a client's own x-request-id included. Every
// ext_proc filter (observing, enforcing, the org gate) sends the id to the
// observer as a request attribute.
func TestEveryRequestGetsAnEnvoyID(t *testing.T) {
	for name, h := range hcms(t) {
		t.Run(name, func(t *testing.T) {
			if get(h.hcm, "generate_request_id") != false {
				t.Errorf("generate_request_id %v: Envoy would add an x-request-id upstream", get(h.hcm, "generate_request_id"))
			}
			filters := asList(get(h.hcm, "http_filters"))
			first := get(filters[0], "typed_config")
			if get(filters[0], "name") != "aintercept.envoy_id" ||
				get(first, "@type") != "type.googleapis.com/envoy.extensions.filters.http.set_filter_state.v3.Config" {
				t.Fatalf("first filter %v", filters[0])
			}
			set := asList(get(first, "on_request_headers"))
			if len(set) != 1 || get(set[0], "object_key") != "aintercept.envoy_id" || get(set[0], "factory_key") != "envoy.string" ||
				get(set[0], "format_string", "text_format_source", "inline_string") != "%UNIQUE_ID%" {
				t.Errorf("set_filter_state %v", set)
			}
			if s := get(set[0], "shared_with_upstream"); s != nil && s != "NONE" {
				t.Errorf("shared_with_upstream %v: the id must stay in Envoy", s)
			}
			n := 0
			for _, f := range filters {
				if get(f, "typed_config", "@type") != "type.googleapis.com/envoy.extensions.filters.http.ext_proc.v3.ExternalProcessor" {
					continue
				}
				n++
				if !slices.Contains(strs(get(f, "typed_config", "request_attributes")), "filter_state['aintercept.envoy_id']") {
					t.Errorf("%s: request_attributes %v", get(f, "name"), get(f, "typed_config", "request_attributes"))
				}
			}
			if want := map[string]int{"transparent": 2, "override/trusted": 3, "override/untrusted": 3}[name]; n != want {
				t.Errorf("%d ext_proc filters, want %d", n, want)
			}
			if added := get(h.hcm, "route_config", "request_headers_to_add"); added != nil {
				t.Errorf("headers added upstream: %v", added)
			}
		})
	}
	// %UNIQUE_ID% appears once per connection manager, in that filter: never in a header value.
	cm := find(render(t, overrideSet(t, "override.trustedProxies[0]=10.0.0.0/8")...), "ConfigMap", "envoy-config")
	if n := strings.Count(get(cm, "data", "envoy.yaml").(string), "%UNIQUE_ID%"); n != 3 {
		t.Errorf("%%UNIQUE_ID%% %d times, want 3 (one per connection manager)", n)
	}
}

// Each connection manager logs to stdout as before, and to the observer in
// its pod over gRPC (the observer cluster, on localhost): its stat prefix as
// the log's name, the request's id, and of the headers only the one the
// stdout line has besides the standard fields.
func TestAccessLogGoesToTheObserver(t *testing.T) {
	for name, h := range hcms(t) {
		t.Run(name, func(t *testing.T) {
			logs := asList(get(h.hcm, "access_log"))
			if got := names(logs); !slices.Equal(got, []string{"envoy.access_loggers.stdout", "envoy.access_loggers.http_grpc"}) {
				t.Fatalf("access logs %v", got)
			}
			if got := get(logs[0], "typed_config", "log_format", "text_format_source", "inline_string"); got != h.stdout {
				t.Errorf("stdout format changed:\n%v\nwant\n%v", got, h.stdout)
			}
			g := get(logs[1], "typed_config")
			if get(g, "@type") != "type.googleapis.com/envoy.extensions.access_loggers.grpc.v3.HttpGrpcAccessLogConfig" {
				t.Errorf("type %v", get(g, "@type"))
			}
			c := get(g, "common_config")
			if get(c, "log_name") != get(h.hcm, "stat_prefix") || get(c, "transport_api_version") != "V3" ||
				get(c, "grpc_service", "envoy_grpc", "cluster_name") != "observer" {
				t.Errorf("common_config %v", c)
			}
			if got := strs(get(c, "filter_state_objects_to_log")); !slices.Equal(got, []string{"aintercept.envoy_id"}) {
				t.Errorf("filter_state_objects_to_log %v", got)
			}
			if got := strs(get(g, "additional_response_headers_to_log")); !slices.Equal(got, []string{"x-envoy-upstream-service-time"}) {
				t.Errorf("additional_response_headers_to_log %v", got)
			}
			for _, k := range []string{"additional_request_headers_to_log", "additional_response_trailers_to_log"} {
				if v := get(g, k); v != nil {
					t.Errorf("%s %v", k, v)
				}
			}
			if v := get(c, "custom_tags"); v != nil {
				t.Errorf("custom_tags %v", v)
			}
		})
	}
}
