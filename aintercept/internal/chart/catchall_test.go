package chart

import (
	"bytes"
	"flag"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A new domain is configuration, not code (docs/PROVIDERS.md, "Adding a
// domain without code"): the filter chain serves interception.allowlist, and
// an allowlisted host with no dedicated route goes through the catch-all
// virtual host to the dynamic forward proxy, observe only.

var updateGolden = flag.Bool("update", false, "rewrite testdata/dedicated-routes.golden.yaml from the chart")

// newHosts are allowlist entries with no dedicated route: an exact host and a
// wildcard.
var newHosts = []string{"new.example.com", "*.wild.example.org"}

// defaultAllowlist is values.yaml's interception.allowlist.
func defaultAllowlist(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(chartDir + "/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := yaml.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	raw, _ := get(v, "interception", "allowlist").(string)
	var out []string
	for _, h := range strings.Split(raw, ",") {
		out = append(out, strings.TrimSpace(h))
	}
	return out
}

// allowlistSet is the --set flag for an allowlist (Helm splits --set on
// unescaped commas).
func allowlistSet(hosts []string) string {
	return "interception.allowlist=" + strings.Join(hosts, `\,`)
}

// withNewHosts is the default allowlist plus newHosts, as an operator would
// write them (spaces, capitals).
func withNewHosts(t *testing.T) string {
	return allowlistSet(append(defaultAllowlist(t), " New.Example.com", "*.wild.example.org "))
}

// envoyConfig renders the chart and returns its Envoy config.
func envoyConfig(t *testing.T, set ...string) map[string]any {
	t.Helper()
	cm := find(render(t, set...), "ConfigMap", "envoy-config")
	if cm == nil {
		t.Fatal("no envoy-config")
	}
	var cfg map[string]any
	if err := yaml.Unmarshal([]byte(get(cm, "data", "envoy.yaml").(string)), &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func httpConnectionManager(cfg map[string]any) any {
	return get(cfg, "static_resources", "listeners", "0", "filter_chains", "0", "filters", "0", "typed_config")
}

func strs(v any) []string {
	var out []string
	for _, x := range asList(v) {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

func names(v any) []string {
	var out []string
	for _, x := range asList(v) {
		s, _ := get(x, "name").(string)
		out = append(out, s)
	}
	return out
}

// The filter chain's server_names and SDS secrets are interception.allowlist,
// trimmed and lowercased, in its order: certsvc mints for exactly these.
func TestServerNamesAreTheAllowlist(t *testing.T) {
	for name, c := range map[string]struct {
		set  []string
		want []string
	}{
		"default":   {nil, defaultAllowlist(t)},
		"new hosts": {[]string{withNewHosts(t)}, append(defaultAllowlist(t), newHosts...)},
	} {
		t.Run(name, func(t *testing.T) {
			fc := get(envoyConfig(t, c.set...), "static_resources", "listeners", "0", "filter_chains", "0")
			if got := strs(get(fc, "filter_chain_match", "server_names")); !slices.Equal(got, c.want) {
				t.Errorf("server_names = %v, want %v", got, c.want)
			}
			sds := get(fc, "transport_socket", "typed_config", "common_tls_context", "tls_certificate_sds_secret_configs")
			if got := names(sds); !slices.Equal(got, c.want) {
				t.Errorf("SDS secrets = %v, want %v", got, c.want)
			}
			for i, s := range asList(sds) {
				if get(s, "sds_config", "initial_fetch_timeout") != "0s" ||
					get(s, "sds_config", "api_config_source", "grpc_services", "0", "envoy_grpc", "cluster_name") != "certsvc" {
					t.Errorf("SDS secret %d isn't fetched from certsvc, waiting for it: %v", i, s)
				}
			}
		})
	}
}

// The catch-all virtual host lists exactly the allowlisted hosts without a
// dedicated route (never "*"), routes them to the dynamic forward proxy with
// the dedicated routes' timeouts (WebSocket upgrades over HTTP/1.1), and turns
// on the :authority check. With no such hosts nothing is added.
func TestCatchallVirtualHost(t *testing.T) {
	hcm := httpConnectionManager(envoyConfig(t, withNewHosts(t)))
	vhs := asList(get(hcm, "route_config", "virtual_hosts"))
	var catchall any
	for _, vh := range vhs {
		if slices.Contains(strs(get(vh, "domains")), "*") {
			t.Errorf("virtual host %v matches every host", get(vh, "name"))
		}
		if get(vh, "name") == "catchall" {
			catchall = vh
		}
	}
	if catchall == nil {
		t.Fatal("no catchall virtual host")
	}
	if got := strs(get(catchall, "domains")); !slices.Equal(got, newHosts) {
		t.Errorf("catchall domains = %v, want %v", got, newHosts)
	}
	if get(catchall, "typed_per_filter_config", "aintercept.authority") == nil {
		t.Error("the catchall virtual host doesn't turn on the :authority check")
	}
	routes := asList(get(catchall, "routes"))
	if len(routes) != 2 {
		t.Fatalf("catchall routes = %v, want a WebSocket route and a default route", routes)
	}
	if get(routes[0], "match", "headers", "0", "name") != "upgrade" {
		t.Errorf("first catchall route isn't the WebSocket upgrade: %v", routes[0])
	}
	for i, cluster := range []string{"upstream_dynamic_ws", "upstream_dynamic"} {
		r := routes[i]
		if get(r, "match", "prefix") != "/" || get(r, "route", "cluster") != cluster ||
			get(r, "route", "timeout") != "0s" || get(r, "route", "idle_timeout") != "300s" {
			t.Errorf("catchall route %d = %v, want prefix / to %s, timeout 0s, idle_timeout 300s", i, r, cluster)
		}
		if get(r, "typed_per_filter_config", "aintercept.enforce") != nil {
			t.Errorf("catchall route %d enforces; catch-all hosts are observe only", i)
		}
	}

	// The :authority check: off by default, first in the chain, and knows the
	// catch-all hosts (an exact host, and a wildcard's suffix: one label).
	filters := asList(get(hcm, "http_filters"))
	if names(filters)[0] != "aintercept.authority" {
		t.Fatalf("http_filters = %v, want aintercept.authority first", names(filters))
	}
	if get(filters[0], "disabled") != true {
		t.Error("aintercept.authority is on for every route; it must be off except on the catch-all")
	}
	code, _ := get(filters[0], "typed_config", "source_codes", "authority", "inline_string").(string)
	for _, want := range []string{`["new.example.com"] = true`, `["wild.example.org"] = true`, "421", "requestedServerName"} {
		if !strings.Contains(code, want) {
			t.Errorf("the :authority check doesn't have %s:\n%s", want, code)
		}
	}

	def := httpConnectionManager(envoyConfig(t))
	for _, vh := range asList(get(def, "route_config", "virtual_hosts")) {
		if get(vh, "name") == "catchall" {
			t.Error("a catchall virtual host with no catch-all hosts")
		}
	}
	if slices.Contains(names(get(def, "http_filters")), "aintercept.authority") {
		t.Error("the :authority check is rendered with no catch-all hosts")
	}
}

// The dynamic forward proxy verifies the upstream: SNI and the certificate's
// SAN come from the request's host (auto_sni, auto_san_validation), against
// the system trust store, resolved through envoy.upstreamDnsResolvers. The
// WebSocket sibling speaks HTTP/1.1 upstream, like the dedicated *_ws clusters.
func TestCatchallUpstreamTLSVerified(t *testing.T) {
	cfg := envoyConfig(t, withNewHosts(t), "envoy.upstreamDnsResolvers={10.0.0.53}")
	clusters := byName(get(cfg, "static_resources", "clusters"))
	dfp := get(httpConnectionManager(cfg), "http_filters")
	var filterCache any
	for _, f := range asList(dfp) {
		if get(f, "name") == "envoy.filters.http.dynamic_forward_proxy" {
			filterCache = get(f, "typed_config", "dns_cache_config")
		}
	}
	for name, alpn := range map[string][]string{"upstream_dynamic": {"h2", "http/1.1"}, "upstream_dynamic_ws": {"http/1.1"}} {
		c := clusters[name]
		if c == nil {
			t.Errorf("no %s cluster", name)
			continue
		}
		cache := get(c, "cluster_type", "typed_config", "dns_cache_config")
		if get(c, "cluster_type", "name") != "envoy.clusters.dynamic_forward_proxy" || get(cache, "name") != "dfp_cache" {
			t.Errorf("%s isn't the dynamic forward proxy on dfp_cache: %v", name, get(c, "cluster_type"))
		}
		if !reflect.DeepEqual(cache, filterCache) {
			t.Errorf("%s's DNS cache differs from the filter's:\n%v\n%v", name, cache, filterCache)
		}
		if a := get(cache, "typed_dns_resolver_config", "typed_config", "resolvers", "0", "socket_address", "address"); a != "10.0.0.53" {
			t.Errorf("%s resolves through %v, want envoy.upstreamDnsResolvers", name, a)
		}
		if get(cache, "typed_dns_resolver_config", "typed_config", "use_resolvers_as_fallback") != false {
			t.Errorf("%s may fall back to the system resolver", name)
		}
		opts := get(c, "typed_extension_protocol_options", "envoy.extensions.upstreams.http.v3.HttpProtocolOptions")
		if get(opts, "upstream_http_protocol_options", "auto_sni") != true || get(opts, "upstream_http_protocol_options", "auto_san_validation") != true {
			t.Errorf("%s: no auto_sni and auto_san_validation: %v", name, opts)
		}
		ctx := get(c, "transport_socket", "typed_config", "common_tls_context")
		if get(ctx, "validation_context", "trusted_ca", "filename") != "/etc/ssl/certs/ca-certificates.crt" {
			t.Errorf("%s doesn't verify against the system trust store: %v", name, get(ctx, "validation_context"))
		}
		if get(ctx, "validation_context", "trust_chain_verification") != nil {
			t.Errorf("%s relaxes chain verification", name)
		}
		if got := strs(get(ctx, "alpn_protocols")); !slices.Equal(got, alpn) {
			t.Errorf("%s ALPN = %v, want %v", name, got, alpn)
		}
	}
	if get(clusters["upstream_dynamic_ws"], "typed_extension_protocol_options", "envoy.extensions.upstreams.http.v3.HttpProtocolOptions",
		"explicit_http_config", "http_protocol_options") == nil {
		t.Error("upstream_dynamic_ws isn't HTTP/1.1 only")
	}
	if _, ok := byName(get(envoyConfig(t), "static_resources", "clusters"))["upstream_dynamic_ws"]; ok {
		t.Error("upstream_dynamic_ws is rendered with no catch-all hosts")
	}
}

// interceptor.enforce needs a dedicated route: the catch-all is observe only.
func TestEnforceNeedsADedicatedRoute(t *testing.T) {
	for _, host := range newHosts {
		out := renderFails(t, withNewHosts(t), "interceptor.endpoint=ic:9100", "interceptor.enforce[0].host="+host)
		if !strings.Contains(out, "dedicated route") || !strings.Contains(out, host) {
			t.Errorf("enforce %s: failure %q doesn't say it needs a dedicated route", host, strings.TrimSpace(out))
		}
	}
	routes := asList(get(byName(get(httpConnectionManager(envoyConfig(t, withNewHosts(t), "interceptor.endpoint=ic:9100",
		"interceptor.enforce[0].host=api.openai.com")), "route_config", "virtual_hosts"))["openai"], "routes"))
	if get(routes[0], "typed_per_filter_config", "aintercept.enforce") == nil {
		t.Error("enforcing a dedicated host alongside catch-all hosts didn't enforce it")
	}
}

// An allowlist entry is a hostname or "*." and a hostname of two labels or
// more: never "*", a partial wildcard, a port or a URL.
func TestAllowlistEntriesAreHostnames(t *testing.T) {
	for _, bad := range []string{"*", "*.com", "foo*.example.com", "a.*.example.com", "new.example.com:8443", "https://new.example.com", "new_host.example.com"} {
		out := renderFails(t, allowlistSet(append(defaultAllowlist(t), bad)))
		if !strings.Contains(out, "interception.allowlist") || !strings.Contains(out, bad) {
			t.Errorf("%q: failure %q doesn't name the entry", bad, strings.TrimSpace(out))
		}
	}
}

// A host with a dedicated route stays in the allowlist (dropping one means
// removing its virtual host and clusters too).
func TestDedicatedHostsStayAllowlisted(t *testing.T) {
	out := renderFails(t, allowlistSet(slices.DeleteFunc(defaultAllowlist(t), func(h string) bool { return h == "api.openai.com" })))
	if !strings.Contains(out, `"api.openai.com"`) || !strings.Contains(out, "dedicated route") {
		t.Errorf("failure %q doesn't say api.openai.com has a dedicated route", strings.TrimSpace(out))
	}
}

// dedicated is the part of the Envoy config the catch-all must never change:
// the HTTP filters (less the :authority check), every virtual host but the
// catch-all, and every cluster but its WebSocket sibling.
func dedicated(cfg map[string]any) map[string]any {
	hcm := httpConnectionManager(cfg)
	keep := func(v any, drop string) []any {
		return slices.DeleteFunc(slices.Clone(asList(v)), func(x any) bool { return get(x, "name") == drop })
	}
	return map[string]any{
		"http_filters":  keep(get(hcm, "http_filters"), "aintercept.authority"),
		"virtual_hosts": keep(get(hcm, "route_config", "virtual_hosts"), "catchall"),
		"clusters":      keep(get(cfg, "static_resources", "clusters"), "upstream_dynamic_ws"),
	}
}

// The dedicated routes, their clusters and the filters are what they were
// before the catch-all, whatever the allowlist adds: an upgrade changes
// nothing for a host that has its own route. (-update rewrites the golden,
// for a deliberate change to a dedicated route.)
func TestDedicatedRoutesUnchanged(t *testing.T) {
	const golden = "testdata/dedicated-routes.golden.yaml"
	got, err := yaml.Marshal(dedicated(envoyConfig(t)))
	if err != nil {
		t.Fatal(err)
	}
	if *updateGolden {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	for name, set := range map[string][]string{"default": nil, "new hosts": {withNewHosts(t)}} {
		got, err := yaml.Marshal(dedicated(envoyConfig(t, set...)))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: the dedicated routes changed (%s); run with -update only if that's deliberate", name, golden)
		}
	}
}
