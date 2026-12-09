package chart

import "testing"

// No listener offers clients extended CONNECT (RFC 8441, WebSocket over
// HTTP/2): no provider does, and a WebSocket that arrives over h2 has no
// Sec-WebSocket-Key, so its upgrade to the HTTP/1.1 upstream goes without
// one and a strict upstream answers 400. Clients then open WebSockets over
// HTTP/1.1, as they would without the proxy; every client-facing HTTP
// connection manager still accepts the upgrade.
func TestNoListenerOffersWebSocketOverHTTP2(t *testing.T) {
	for _, c := range []struct {
		name string
		set  []string
	}{
		{"default", nil},
		{"override", overrideSet(t)},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := envoyConfigOf(t, render(t, c.set...))
			hcms := 0
			for _, l := range asList(get(cfg, "static_resources", "listeners")) {
				for _, fc := range asList(get(l, "filter_chains")) {
					for _, f := range asList(get(fc, "filters")) {
						if get(f, "name") != "envoy.filters.network.http_connection_manager" {
							continue
						}
						hcms++
						name := get(l, "name")
						if v := get(f, "typed_config", "http2_protocol_options", "allow_connect"); v == true {
							t.Errorf("listener %v offers clients extended CONNECT", name)
						}
						ws := false
						for _, u := range asList(get(f, "typed_config", "upgrade_configs")) {
							ws = ws || get(u, "upgrade_type") == "websocket"
						}
						if !ws && name != "admin" {
							t.Errorf("listener %v doesn't accept WebSocket upgrades", name)
						}
					}
				}
			}
			if hcms == 0 {
				t.Fatal("no HTTP connection manager rendered")
			}
		})
	}
}

// Every filter that sees responses (observing or enforcing, on every
// listener) is sent Envoy's response.code_details with the response headers:
// how the observer tells the upstream's answer (a refused WebSocket upgrade's
// 400) from one Envoy made itself, which it records as the call's error.
func TestCallFiltersSendResponseCodeDetails(t *testing.T) {
	enforce := []string{"interceptor.endpoint=ic:9100", "interceptor.enforce[0].host=api.openai.com"}
	for _, c := range []struct {
		name string
		set  []string
	}{
		{"default", nil},
		{"enforce", enforce},
		{"override", append(overrideSet(t), enforce...)},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := envoyConfigOf(t, render(t, c.set...))
			filters := 0
			for _, l := range asList(get(cfg, "static_resources", "listeners")) {
				for _, fc := range asList(get(l, "filter_chains")) {
					for _, f := range asList(get(fc, "filters")) {
						for _, hf := range asList(get(f, "typed_config", "http_filters")) {
							tc := get(hf, "typed_config")
							if get(tc, "processing_mode", "response_header_mode") != "SEND" {
								continue
							}
							filters++
							sent := false
							for _, a := range asList(get(tc, "response_attributes")) {
								sent = sent || a == "response.code_details"
							}
							if !sent {
								t.Errorf("listener %v, filter %v: no response.code_details", get(l, "name"), get(hf, "name"))
							}
						}
					}
				}
			}
			if filters == 0 {
				t.Fatal("no filter that sees responses rendered")
			}
		})
	}
}
