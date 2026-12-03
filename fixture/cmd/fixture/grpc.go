package main

// A gRPC route for the catch-all's end-to-end test (scripts/test-interceptor.sh):
// gRPC goes through the proxy to a host with no dedicated route, over HTTP/2
// on both sides.

import (
	"io"
	"net/http"
	"strings"
)

func grpcRoutes(mux *http.ServeMux) {
	// POST /grpc.health.v1.Health/Check: answered SERVING. Only gRPC over
	// HTTP/2 is answered, so a call that reached here proves the upstream hop
	// negotiated h2.
	mux.HandleFunc("/grpc.health.v1.Health/Check", func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc") {
			http.Error(w, "gRPC over HTTP/2 only", http.StatusBadRequest)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/grpc")
		w.Header().Set("Trailer", "Grpc-Status")
		w.WriteHeader(http.StatusOK)
		// One length-prefixed message: HealthCheckResponse{status: SERVING}.
		_, _ = w.Write([]byte{0, 0, 0, 0, 2, 0x08, 0x01})
		w.Header().Set("Grpc-Status", "0")
	})
}
