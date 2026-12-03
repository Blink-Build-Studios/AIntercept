package main

// Routes for override mode's end-to-end test (docs/OVERRIDE.md;
// aintercept/internal/e2e/override_test.go): what the upstream received, and
// the identity lookups the org gate decides from. Synthetic content only.

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// The end-to-end test's fake Anthropic API keys and their organizations
// (GET /v1/organizations/me): one in the allowed organization, one in
// another, one whose lookup is slow; any other key is refused (401), so its
// organization is unknown until a response names it.
const (
	E2EKeyAllowed = "sk-ant-api03-E2E-ALLOWED-FAKE"
	E2EKeyForeign = "sk-ant-api03-E2E-FOREIGN-FAKE"
	E2EKeySlow    = "sk-ant-api03-E2E-SLOW-FAKE"
	E2EOrgAllowed = "e2e-org"
	E2EOrgForeign = "e2e-other-org"
)

func overrideRoutes(mux *http.ServeMux) {
	// GET /headers, /headers/<anything>: the request as the upstream
	// received it.
	headers := func(w http.ResponseWriter, r *http.Request) {
		h := map[string]string{}
		for k, v := range r.Header {
			h[strings.ToLower(k)] = strings.Join(v, ",")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"host": r.Host, "proto": r.Proto, "headers": h, "marker": Marker})
	}
	mux.HandleFunc("/headers", headers)
	mux.HandleFunc("/headers/", headers)

	// GET /v1/organizations/me: the Anthropic API key's organization (the
	// observer's identity lookup; its test origin is this fixture).
	mux.HandleFunc("/v1/organizations/me", func(w http.ResponseWriter, r *http.Request) {
		org := ""
		switch r.Header.Get("x-api-key") {
		case E2EKeyAllowed:
			org = E2EOrgAllowed
		case E2EKeyForeign:
			org = E2EOrgForeign
		case E2EKeySlow:
			time.Sleep(time.Second)
			org = E2EOrgAllowed
		default:
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"` + org + `","type":"organization","name":"E2E"}`))
	})
}
