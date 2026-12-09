package extproc

import (
	"testing"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

// withEnvoyID gives a request headers message the id Envoy generated for the
// request (its set_filter_state filter's %UNIQUE_ID%, sent as a request
// attribute), beside the peer address, as the chart's filters send them.
func withEnvoyID(req *extprocv3.ProcessingRequest, id string) *extprocv3.ProcessingRequest {
	req.Attributes = map[string]*structpb.Struct{extProcAttributesKey: {Fields: map[string]*structpb.Value{
		"source.address": structpb.NewStringValue("10.0.0.7:5555"),
		EnvoyIDAttribute: structpb.NewStringValue(id)}}}
	return req
}

const testEnvoyID = "0b7f2c4e-9a51-4d8e-b3c6-2f1e8d9a7c55"

// The id Envoy gave the request is the call's: on its request headers row and
// on the row that ends it (complete, disconnect), observed or enforced, so the
// access-log line Envoy wrote for it joins to its calls row.
func TestTheCallCarriesEnvoysID(t *testing.T) {
	for _, mode := range []struct {
		name    string
		enforce bool
	}{{"observe", false}, {"enforce", true}} {
		t.Run(mode.name+"/complete", func(t *testing.T) {
			evs := streamEnd(t, mode.enforce, nil, withEnvoyID(eReqHeaders(false, anthropicCall...), testEnvoyID),
				eReqBody(`{"model":"m","messages":[]}`, true),
				respHeaders(false, "via_upstream", ":status", "200"), respBody([]byte("{}"), true))
			for _, p := range []events.Phase{events.PhaseRequestHeaders, events.PhaseComplete} {
				rows := byPhase(evs, p)
				if len(rows) != 1 || rows[0].EnvoyID != testEnvoyID {
					t.Errorf("%s rows %+v, want envoy id %s", p, rows, testEnvoyID)
				}
			}
			for _, e := range evs {
				if e.Phase != events.PhaseRequestHeaders && e.Phase != events.PhaseComplete && e.EnvoyID != "" {
					t.Errorf("%s row carries the envoy id", e.Phase)
				}
			}
		})
		t.Run(mode.name+"/disconnect", func(t *testing.T) {
			evs := streamEnd(t, mode.enforce, canceled, withEnvoyID(eReqHeaders(false, anthropicCall...), testEnvoyID))
			if d := byPhase(evs, events.PhaseDisconnect); len(d) != 1 || d[0].EnvoyID != testEnvoyID {
				t.Errorf("disconnect rows %+v", d)
			}
		})
	}
}

// Without the attribute (an Envoy config from before it) the call has no
// envoy id, and a value that isn't an id (a filter misconfigured to send
// something else) is never recorded.
func TestEnvoyIDOnlyWhenItIsOne(t *testing.T) {
	for _, c := range []struct{ name, id, want string }{
		{"absent", "", ""},
		{"uuid", testEnvoyID, testEnvoyID},
		{"upper", "0B7F2C4E-9A51-4D8E-B3C6-2F1E8D9A7C55", "0B7F2C4E-9A51-4D8E-B3C6-2F1E8D9A7C55"},
		{"header-like", "Bearer sk-ant-api03-secret", ""},
		{"too long", "0b7f2c4e-9a51-4d8e-b3c6-2f1e8d9a7c55-0b7f2c4e-9a51-4d8e-b3c6-2f1e8d9a7c55", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := eReqHeaders(true, ":authority", "api.example.test", ":method", "GET", ":path", "/v1/thing")
			if c.id != "" {
				req = withEnvoyID(req, c.id)
			}
			evs := streamEnd(t, false, nil, req, respHeaders(true, "via_upstream", ":status", "204"))
			for _, p := range []events.Phase{events.PhaseRequestHeaders, events.PhaseComplete} {
				if rows := byPhase(evs, p); len(rows) != 1 || rows[0].EnvoyID != c.want {
					t.Errorf("%s: envoy id %+v, want %q", p, rows, c.want)
				}
			}
		})
	}
}
