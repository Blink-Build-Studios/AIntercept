package chart

import (
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Override mode (docs/OVERRIDE.md): clients opt in by setting a base URL to
// an alias host; the override listener sends each alias's calls to its
// upstream's own cluster with the same rules as the transparent listener,
// behind the org gate.

// overrideSet is override on with two aliases: one to a dedicated route, one
// to a host only the catch-all serves; and an Anthropic organization.
func overrideSet(t *testing.T, extra ...string) []string {
	return append([]string{
		withNewHosts(t),
		"override.enabled=true",
		"override.aliases[0].host=Claude.Example.com",
		"override.aliases[0].upstream=api.anthropic.com",
		"override.aliases[1].host=new-alias.example.com",
		"override.aliases[1].upstream=new.example.com",
		"override.organizations.anthropic[0]=org-1",
	}, extra...)
}

// envoyConfigOf is the Envoy config in rendered objects.
func envoyConfigOf(t *testing.T, docs []map[string]any) map[string]any {
	t.Helper()
	var cfg map[string]any
	if err := yaml.Unmarshal([]byte(get(find(docs, "ConfigMap", "envoy-config"), "data", "envoy.yaml").(string)), &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// overrideListener is the rendered override listener, or nil.
func overrideListener(cfg map[string]any) any {
	for _, l := range asList(get(cfg, "static_resources", "listeners")) {
		if get(l, "name") == "override_listener" {
			return l
		}
	}
	return nil
}

func overrideHCM(t *testing.T, l any, chain int) any {
	t.Helper()
	hcm := get(l, "filter_chains", string(rune('0'+chain)), "filters", "0", "typed_config")
	if hcm == nil {
		t.Fatalf("override filter chain %d has no HTTP connection manager", chain)
	}
	return hcm
}

// Off by default: no listener, no Service, no observer settings.
func TestOverrideOffByDefault(t *testing.T) {
	docs := render(t)
	cm := find(docs, "ConfigMap", "envoy-config")
	if cfg := get(cm, "data", "envoy.yaml").(string); strings.Contains(cfg, "override_listener") || strings.Contains(cfg, "x-aintercept-override") {
		t.Error("the default Envoy config has override's listener")
	}
	if find(docs, "Service", "envoy-override") != nil {
		t.Error("an envoy-override Service by default")
	}
	for name := range envOf(container(docs, "Deployment", "envoy", "observer")) {
		if strings.HasPrefix(name, "OBSERVER_OVERRIDE_") {
			t.Errorf("observer env %s by default", name)
		}
	}
}

// Each alias gets one virtual host matching it exactly: its upstream's own
// routes (WebSocket and default, streaming timeouts), its upstream's cluster,
// and :authority rewritten to the upstream. An alias to a catch-all host goes
// to the dynamic forward proxy, which resolves the rewritten host. Nothing
// else is forwarded: any other Host gets Envoy's own 404, unobserved.
func TestOverrideVirtualHosts(t *testing.T) {
	cfg := envoyConfig(t, overrideSet(t)...)
	l := overrideListener(cfg)
	if l == nil {
		t.Fatal("no override listener")
	}
	if get(l, "address", "socket_address", "port_value") != 8080 {
		t.Errorf("port %v, want 8080", get(l, "address", "socket_address", "port_value"))
	}
	hcm := overrideHCM(t, l, 0)
	vhs := byName(get(hcm, "route_config", "virtual_hosts"))
	for name, want := range map[string]struct {
		domain, rewrite, cluster, ws string
	}{
		"override_claude_example_com":    {"claude.example.com", "api.anthropic.com", "upstream_anthropic", "upstream_anthropic_ws"},
		"override_new_alias_example_com": {"new-alias.example.com", "new.example.com", "upstream_dynamic", "upstream_dynamic_ws"},
	} {
		vh := vhs[name]
		if vh == nil {
			t.Fatalf("no virtual host %s (have %v)", name, names(get(hcm, "route_config", "virtual_hosts")))
		}
		if got := strs(get(vh, "domains")); !slices.Equal(got, []string{want.domain}) {
			t.Errorf("%s domains %v", name, got)
		}
		routes := asList(get(vh, "routes"))
		if len(routes) != 2 {
			t.Fatalf("%s: %d routes, want WebSocket and default", name, len(routes))
		}
		for i, cluster := range []string{want.ws, want.cluster} {
			r := get(routes[i], "route")
			if get(r, "cluster") != cluster || get(r, "host_rewrite_literal") != want.rewrite ||
				get(r, "timeout") != "0s" || get(r, "idle_timeout") != "300s" {
				t.Errorf("%s route %d: %v", name, i, r)
			}
		}
		if want.cluster == "upstream_dynamic" {
			if got := get(vh, "typed_per_filter_config", "envoy.filters.http.dynamic_forward_proxy", "host_rewrite_literal"); got != want.rewrite {
				t.Errorf("%s: the dynamic forward proxy resolves %v, want %s", name, got, want.rewrite)
			}
		}
	}
	unknown := vhs["override_unknown_host"]
	if unknown == nil || !slices.Equal(strs(get(unknown, "domains")), []string{"*"}) {
		t.Fatalf("no 404 virtual host for other hosts: %v", unknown)
	}
	for _, r := range asList(get(unknown, "routes")) {
		if get(r, "route") != nil || get(r, "direct_response", "status") != 404 {
			t.Errorf("other hosts: %v; want only Envoy's own 404, never a cluster", r)
		}
	}
	for _, f := range []string{"envoy.filters.http.ext_proc", "aintercept.org_gate"} {
		if get(unknown, "typed_per_filter_config", f, "disabled") != true {
			t.Errorf("%s isn't off for other hosts", f)
		}
	}
	// The transparent listener is untouched by aliases.
	for _, vh := range asList(get(httpConnectionManager(cfg), "route_config", "virtual_hosts")) {
		for _, d := range strs(get(vh, "domains")) {
			if strings.Contains(d, "alias") || d == "claude.example.com" {
				t.Errorf("the transparent listener serves alias %s", d)
			}
		}
	}
}

// The override listener's filters: the ingress's headers off, the org gate
// (blocking, request headers only, failing open), the same observing filter
// as the transparent listener's, marked as override's, the dynamic forward
// proxy and the router.
func TestOverrideFilters(t *testing.T) {
	hcm := overrideHCM(t, overrideListener(envoyConfig(t, overrideSet(t)...)), 0)
	filters := asList(get(hcm, "http_filters"))
	if got := names(filters); !slices.Equal(got, []string{"aintercept.envoy_id", "aintercept.ingress_headers", "aintercept.org_gate",
		"envoy.filters.http.ext_proc", "envoy.filters.http.dynamic_forward_proxy", "envoy.filters.http.router"}) {
		t.Fatalf("filters %v", got)
	}
	filters = filters[1:] // after the request's Envoy id (envoylog_test.go)
	gate := get(filters[1], "typed_config")
	if get(gate, "observability_mode") == true || get(gate, "failure_mode_allow") != true {
		t.Errorf("gate: %v; want blocking, failing open", gate)
	}
	pm := get(gate, "processing_mode")
	if get(pm, "request_header_mode") != "SEND" || get(pm, "response_header_mode") != "SKIP" ||
		get(pm, "request_body_mode") != "NONE" || get(pm, "response_body_mode") != "NONE" {
		t.Errorf("gate processing mode %v; want request headers only", pm)
	}
	// The enforce identity wait (300 ms by default), at least the observing filter's 1 s.
	if get(gate, "message_timeout") != "1s" {
		t.Errorf("gate message_timeout %v", get(gate, "message_timeout"))
	}
	if md := get(gate, "grpc_service", "initial_metadata", "0"); get(md, "key") != "x-aintercept-override" || get(md, "value") != "gate" {
		t.Errorf("gate metadata %v", md)
	}
	obs := get(filters[2], "typed_config")
	if get(obs, "observability_mode") != true || get(obs, "failure_mode_allow") != true {
		t.Errorf("observing filter %v", obs)
	}
	if md := get(obs, "grpc_service", "initial_metadata", "0"); get(md, "key") != "x-aintercept-override" || get(md, "value") != "call" {
		t.Errorf("observing filter metadata %v", md)
	}
	// The gate's headers: a client's copy is gone before the gate, and both
	// are gone before upstream, with the ingress's and Envoy's own.
	early := get(hcm, "early_header_mutation_extensions", "0", "typed_config", "mutations")
	if get(early, "0", "remove_on_match", "key_matcher", "prefix") != "x-aintercept-" {
		t.Errorf("early mutations %v; want x-aintercept-* removed", early)
	}
	removed := strs(get(hcm, "route_config", "request_headers_to_remove"))
	for _, h := range []string{"x-aintercept-org-check", "x-aintercept-org", "x-forwarded-proto", "x-forwarded-for", "x-envoy-internal", "x-envoy-external-address"} {
		if !slices.Contains(removed, h) {
			t.Errorf("%s isn't removed before upstream (%v)", h, removed)
		}
	}
	ingress := get(filters[0], "typed_config", "mutations", "request_mutations")
	var prefixes, exact []string
	for _, m := range asList(ingress) {
		if p, ok := get(m, "remove_on_match", "key_matcher", "prefix").(string); ok {
			prefixes = append(prefixes, p)
		}
		if r, ok := get(m, "remove").(string); ok {
			exact = append(exact, r)
		}
	}
	if !slices.Contains(prefixes, "cf-") || !slices.Contains(exact, "x-forwarded-for") || !slices.Contains(exact, "cf-connecting-ip") {
		t.Errorf("ingress headers removed: %v %v", prefixes, exact)
	}
	if get(hcm, "strip_any_host_port") != true || get(hcm, "scheme_header_transformation", "scheme_to_overwrite") != "https" {
		t.Errorf("hcm %v", hcm)
	}
}

// With allowAnyOrganization there's nothing to gate: no gate filter, so no
// call waits on one.
func TestOverrideAllowAnyHasNoGate(t *testing.T) {
	set := overrideSet(t, "override.organizations.anthropic=null", "override.allowAnyOrganization=true")
	hcm := overrideHCM(t, overrideListener(envoyConfig(t, set...)), 0)
	if slices.Contains(names(get(hcm, "http_filters")), "aintercept.org_gate") {
		t.Error("a gate filter with allowAnyOrganization")
	}
	env := envOf(container(render(t, set...), "Deployment", "envoy", "observer"))
	if env["OBSERVER_OVERRIDE_ALLOW_ANY_ORGANIZATION"] != "true" {
		t.Errorf("observer env %v", env)
	}
}

// Trusted proxies decide the client IP: from one, its configured header
// (Envoy's original-IP detection); from any other peer, the connection's
// own address, the header stripped before anything reads it.
func TestOverrideTrustedProxies(t *testing.T) {
	for _, c := range []struct {
		header, ext string
	}{{"cf-connecting-ip", "envoy.extensions.http.original_ip_detection.custom_header"}, {"x-forwarded-for", "envoy.extensions.http.original_ip_detection.xff"}} {
		l := overrideListener(envoyConfig(t, overrideSet(t, "override.trustedProxies[0]=10.0.0.0/8", "override.clientIPHeader="+c.header)...))
		chains := asList(get(l, "filter_chains"))
		if len(chains) != 2 {
			t.Fatalf("%d filter chains, want trusted and the rest", len(chains))
		}
		trusted, other := overrideHCM(t, l, 0), overrideHCM(t, l, 1)
		if r := get(chains[0], "filter_chain_match", "direct_source_prefix_ranges", "0"); get(r, "address_prefix") != "10.0.0.0" || get(r, "prefix_len") != 8 {
			t.Errorf("%s: trusted chain matches %v", c.header, r)
		}
		if get(chains[1], "filter_chain_match") != nil {
			t.Errorf("%s: the other chain matches %v; want every other peer", c.header, get(chains[1], "filter_chain_match"))
		}
		ext := get(trusted, "original_ip_detection_extensions", "0")
		if get(ext, "name") != c.ext || get(trusted, "use_remote_address") == true {
			t.Errorf("%s: trusted chain's detection %v", c.header, ext)
		}
		if c.ext == "envoy.extensions.http.original_ip_detection.custom_header" && get(ext, "typed_config", "header_name") != c.header {
			t.Errorf("%s: header %v", c.header, get(ext, "typed_config", "header_name"))
		}
		if get(other, "use_remote_address") != true || get(other, "original_ip_detection_extensions") != nil {
			t.Errorf("%s: other peers' chain %v", c.header, other)
		}
		var early []string
		for _, m := range asList(get(other, "early_header_mutation_extensions", "0", "typed_config", "mutations")) {
			if r, ok := get(m, "remove").(string); ok {
				early = append(early, r)
			}
		}
		if !slices.Contains(early, c.header) {
			t.Errorf("%s: other peers' copy isn't stripped first (%v)", c.header, early)
		}
	}
	// Without trusted proxies, one chain: every peer is the connection's.
	l := overrideListener(envoyConfig(t, overrideSet(t)...))
	if n := len(asList(get(l, "filter_chains"))); n != 1 || get(overrideHCM(t, l, 0), "use_remote_address") != true {
		t.Errorf("no trusted proxies: %d chains", n)
	}
}

// Plain HTTP behind a TLS-terminating ingress by default; TLS from a Secret
// when one is named, mounted into Envoy.
func TestOverrideListenerTLS(t *testing.T) {
	if ts := get(overrideListener(envoyConfig(t, overrideSet(t)...)), "filter_chains", "0", "transport_socket"); ts != nil {
		t.Errorf("plain listener has a transport socket %v", ts)
	}
	set := overrideSet(t, "override.listener.tls.secretName=alias-tls", "override.listener.port=8443")
	l := overrideListener(envoyConfig(t, set...))
	ctx := get(l, "filter_chains", "0", "transport_socket", "typed_config", "common_tls_context")
	sds := get(ctx, "tls_certificate_sds_secret_configs", "0")
	if get(sds, "name") != "override_tls" || get(sds, "sds_config", "path_config_source", "path") != "/etc/envoy/override-sds.yaml" {
		t.Errorf("TLS context %v; want the Secret's certificate over file-based SDS", ctx)
	}
	// The SDS file names the mounted Secret's files and watches their
	// directory, so a renewal is picked up live.
	sdsFile, _ := get(find(render(t, set...), "ConfigMap", "envoy-config"), "data", "override-sds.yaml").(string)
	for _, want := range []string{"/etc/aintercept/override-tls/tls.crt", "/etc/aintercept/override-tls/tls.key", "watched_directory: { path: /etc/aintercept/override-tls }"} {
		if !strings.Contains(sdsFile, want) {
			t.Errorf("override-sds.yaml has no %q:\n%s", want, sdsFile)
		}
	}
	docs := render(t, set...)
	envoy := container(docs, "Deployment", "envoy", "envoy")
	var mounted bool
	for _, m := range asList(get(envoy, "volumeMounts")) {
		mounted = mounted || get(m, "mountPath") == "/etc/aintercept/override-tls"
	}
	vols := byName(get(find(docs, "Deployment", "envoy"), "spec", "template", "spec", "volumes"))
	if !mounted || get(vols["override-tls"], "secret", "secretName") != "alias-tls" {
		t.Errorf("the Secret isn't mounted into Envoy: %v", vols["override-tls"])
	}
	svc := find(docs, "Service", "envoy-override")
	if svc == nil || get(svc, "spec", "ports", "0", "port") != 8443 || get(svc, "spec", "type") != "ClusterIP" {
		t.Errorf("Service %v", svc)
	}
}

// The observer gets the aliases and the organizations.
func TestOverrideObserverEnv(t *testing.T) {
	env := envOf(container(render(t, overrideSet(t, "override.organizations.chatgpt[0]=ws-1", "override.organizations.chatgpt[1]=ws-2")...),
		"Deployment", "envoy", "observer"))
	for k, want := range map[string]string{
		"OBSERVER_OVERRIDE_ALIASES":                 "claude.example.com=api.anthropic.com,new-alias.example.com=new.example.com",
		"OBSERVER_OVERRIDE_ORGANIZATIONS_ANTHROPIC": "org-1",
		"OBSERVER_OVERRIDE_ORGANIZATIONS_OPENAI":    "",
		"OBSERVER_OVERRIDE_ORGANIZATIONS_CHATGPT":   "ws-1,ws-2",
		"OBSERVER_OVERRIDE_ALLOW_ANY_ORGANIZATION":  "false",
	} {
		if env[k] != want {
			t.Errorf("%s = %v, want %q", k, env[k], want)
		}
	}
}

// Interceptor enforcement applies to an alias's calls exactly as to the
// transparent listener's: its upstream's enforce routes, ahead of its observe
// routes, with :authority rewritten.
func TestOverrideEnforce(t *testing.T) {
	set := overrideSet(t, "interceptor.endpoint=ic:9100", "interceptor.enforce[0].host=api.anthropic.com",
		"interceptor.enforce[0].paths[0]=/v1/messages")
	hcm := overrideHCM(t, overrideListener(envoyConfig(t, set...)), 0)
	if !slices.Contains(names(get(hcm, "http_filters")), "aintercept.enforce") {
		t.Fatal("no enforcing filter on the override listener")
	}
	for _, f := range asList(get(hcm, "http_filters")) {
		if get(f, "name") == "aintercept.enforce" {
			if md := get(f, "typed_config", "grpc_service", "initial_metadata", "0"); get(md, "value") != "call" {
				t.Errorf("enforcing filter metadata %v", md)
			}
		}
	}
	routes := asList(get(byName(get(hcm, "route_config", "virtual_hosts"))["override_claude_example_com"], "routes"))
	if len(routes) != 4 {
		t.Fatalf("%d routes, want the enforce pair then the observe pair", len(routes))
	}
	for i, r := range routes[:2] {
		if get(r, "match", "prefix") != "/v1/messages" || get(r, "route", "host_rewrite_literal") != "api.anthropic.com" ||
			get(r, "typed_per_filter_config", "aintercept.enforce") == nil {
			t.Errorf("enforce route %d: %v", i, r)
		}
	}
}

// What the chart refuses, each with a message that says why.
func TestOverrideGuards(t *testing.T) {
	for name, c := range map[string]struct {
		set  []string
		want string
	}{
		"no aliases": {[]string{"override.enabled=true", "override.allowAnyOrganization=true"}, "override.aliases"},
		"an upstream outside the allowlist": {[]string{"override.enabled=true", "override.allowAnyOrganization=true",
			"override.aliases[0].host=a.example.com", "override.aliases[0].upstream=api.example.org"}, "isn't in interception.allowlist"},
		"a wildcard upstream": {[]string{"override.enabled=true", "override.allowAnyOrganization=true",
			"override.aliases[0].host=a.example.com", "override.aliases[0].upstream=*.oaiusercontent.com"}, "isn't a host"},
		"a repeated alias": {[]string{"override.enabled=true", "override.allowAnyOrganization=true",
			"override.aliases[0].host=a.example.com", "override.aliases[0].upstream=api.anthropic.com",
			"override.aliases[1].host=A.example.com", "override.aliases[1].upstream=api.openai.com"}, "more than once"},
		"an alias that's a provider host": {[]string{"override.enabled=true", "override.allowAnyOrganization=true",
			"override.aliases[0].host=api.openai.com", "override.aliases[0].upstream=api.anthropic.com"}, "intercepted host"},
		"an alias under an intercepted wildcard": {[]string{"override.enabled=true", "override.allowAnyOrganization=true",
			"override.aliases[0].host=x.oaiusercontent.com", "override.aliases[0].upstream=api.anthropic.com"}, "intercepted host"},
		"an alias that isn't a hostname": {[]string{"override.enabled=true", "override.allowAnyOrganization=true",
			"override.aliases[0].host=https://a.example.com", "override.aliases[0].upstream=api.anthropic.com"}, "isn't a hostname"},
		"no organizations": {[]string{"override.enabled=true",
			"override.aliases[0].host=a.example.com", "override.aliases[0].upstream=api.anthropic.com"}, "open relay"},
		"organizations and allow-any": {[]string{"override.enabled=true", "override.allowAnyOrganization=true",
			"override.organizations.anthropic[0]=org-1",
			"override.aliases[0].host=a.example.com", "override.aliases[0].upstream=api.anthropic.com"}, "not both"},
		"an alias whose provider has no organizations": {[]string{"override.enabled=true",
			"override.organizations.anthropic[0]=org-1",
			"override.aliases[0].host=a.example.com", "override.aliases[0].upstream=api.openai.com"}, "override.organizations.openai"},
		"a trusted proxy that isn't a CIDR": {[]string{"override.enabled=true", "override.allowAnyOrganization=true",
			"override.aliases[0].host=a.example.com", "override.aliases[0].upstream=api.anthropic.com",
			"override.trustedProxies[0]=cloudflared"}, "CIDR"},
		"an IPv4 prefix over 32": {[]string{"override.enabled=true", "override.allowAnyOrganization=true",
			"override.aliases[0].host=a.example.com", "override.aliases[0].upstream=api.anthropic.com",
			"override.trustedProxies[0]=10.0.0.0/33"}, "CIDR"},
		"an IPv4 octet over 255": {[]string{"override.enabled=true", "override.allowAnyOrganization=true",
			"override.aliases[0].host=a.example.com", "override.aliases[0].upstream=api.anthropic.com",
			"override.trustedProxies[0]=10.0.0.256/32"}, "CIDR"},
		"an IPv6 prefix over 128": {[]string{"override.enabled=true", "override.allowAnyOrganization=true",
			"override.aliases[0].host=a.example.com", "override.aliases[0].upstream=api.anthropic.com",
			"override.trustedProxies[0]=fd00::/129"}, "CIDR"},
		"the listener on Envoy's TLS port": {[]string{"override.enabled=true", "override.allowAnyOrganization=true",
			"override.aliases[0].host=a.example.com", "override.aliases[0].upstream=api.anthropic.com",
			"override.listener.port=443"}, "override.listener.port"},
		"the listener on Envoy's admin port": {[]string{"override.enabled=true", "override.allowAnyOrganization=true",
			"override.aliases[0].host=a.example.com", "override.aliases[0].upstream=api.anthropic.com",
			"override.listener.port=9901"}, "override.listener.port"},
		"the listener on the observer's port": {[]string{"override.enabled=true", "override.allowAnyOrganization=true",
			"override.aliases[0].host=a.example.com", "override.aliases[0].upstream=api.anthropic.com",
			"override.listener.port=9001"}, "override.listener.port"},
		"the listener on the observer's gRPC port": {[]string{"override.enabled=true", "override.allowAnyOrganization=true",
			"override.aliases[0].host=a.example.com", "override.aliases[0].upstream=api.anthropic.com",
			"override.listener.port=9000"}, "override.listener.port"},
		"a port out of range": {[]string{"override.enabled=true", "override.allowAnyOrganization=true",
			"override.aliases[0].host=a.example.com", "override.aliases[0].upstream=api.anthropic.com",
			"override.listener.port=70000"}, "override.listener.port"},
	} {
		t.Run(name, func(t *testing.T) {
			out := renderFails(t, c.set...)
			if !strings.Contains(out, c.want) {
				t.Errorf("failure %q doesn't say %q", strings.TrimSpace(out), c.want)
			}
		})
	}
}

// Trusted proxies take IPv4 and IPv6 CIDRs, IPv4-mapped IPv6 among them.
func TestOverrideTrustedProxyCIDRs(t *testing.T) {
	for _, cidr := range []string{"10.0.0.0/8", "0.0.0.0/0", "fd00::/8", "2001:db8::/32", "::ffff:10.0.0.0/104", "::/0", "192.0.2.1/32"} {
		l := overrideListener(envoyConfig(t, overrideSet(t, "override.trustedProxies[0]="+cidr)...))
		if l == nil {
			t.Errorf("%s: no listener", cidr)
		}
	}
}

// Without a listener block, or without its tls block, the listener is plain
// HTTP on 8080.
func TestOverrideListenerDefaults(t *testing.T) {
	for _, set := range [][]string{{"override.listener.tls=null"}, {"override.listener=null"}} {
		docs := render(t, overrideSet(t, set...)...)
		l := overrideListener(envoyConfigOf(t, docs))
		if l == nil || get(l, "address", "socket_address", "port_value") != 8080 || get(l, "filter_chains", "0", "transport_socket") != nil {
			t.Errorf("%v: listener %v", set, get(l, "address"))
		}
		if svc := find(docs, "Service", "envoy-override"); get(svc, "spec", "ports", "0", "port") != 8080 {
			t.Errorf("%v: Service %v", set, svc)
		}
	}
}
