package observer

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	alsdatav3 "github.com/envoyproxy/go-control-plane/envoy/data/accesslog/v3"
	alsv3 "github.com/envoyproxy/go-control-plane/envoy/service/accesslog/v3"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/membudget"
)

// Envoy's access log, through the observer to the object store (docs/MCP.md,
// envoy_log): each line Envoy sends over its gRPC access-log service becomes
// one NDJSON line of the allowlisted fields, written gzipped under
// <prefix>/envoy-log/<date>/<hour>/<MMSSmmm>-<pod>.ndjson.gz.

type putRecorder struct {
	mu   sync.Mutex
	keys []string
	objs map[string][]byte
}

func (p *putRecorder) put(key string, body []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.objs == nil {
		p.objs = map[string][]byte{}
	}
	p.keys = append(p.keys, key)
	p.objs[key] = body
	return nil
}

func (p *putRecorder) lines(t *testing.T) []map[string]any {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []map[string]any
	for _, k := range p.keys {
		zr, err := gzip.NewReader(bytes.NewReader(p.objs[k]))
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		b, _ := io.ReadAll(zr)
		for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var m map[string]any
			if err := json.Unmarshal([]byte(l), &m); err != nil {
				t.Fatalf("%s: %q: %v", k, l, err)
			}
			out = append(out, m)
		}
	}
	return out
}

var logAt = time.Date(2026, 12, 9, 20, 44, 9, 968_275_000, time.UTC)

const logID = "262f0e5e-70d8-42ef-a4b1-d718e16ef0d7"

func strAny(t *testing.T, v string) *anypb.Any {
	a, err := anypb.New(wrapperspb.String(v))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func addr(ip string, port uint32) *corev3.Address {
	return &corev3.Address{Address: &corev3.Address_SocketAddress{SocketAddress: &corev3.SocketAddress{
		Address: ip, PortSpecifier: &corev3.SocketAddress_PortValue{PortValue: port}}}}
}

// entry is one of Envoy's HTTP access-log entries, with every field the
// stdout line has and several it must never pass on.
func entry(t *testing.T) *alsdatav3.HTTPAccessLogEntry {
	return &alsdatav3.HTTPAccessLogEntry{
		ProtocolVersion: alsdatav3.HTTPAccessLogEntry_HTTP2,
		CommonProperties: &alsdatav3.AccessLogCommon{
			StartTime:                     timestamppb.New(logAt),
			Duration:                      durationpb.New(1234567 * time.Microsecond),
			DownstreamRemoteAddress:       addr("203.0.113.7", 50123),
			DownstreamDirectRemoteAddress: addr("10.0.0.2", 40000),
			UpstreamRemoteAddress:         addr("198.51.100.9", 443),
			UpstreamCluster:               "upstream_anthropic",
			ResponseFlags:                 &alsdatav3.ResponseFlags{UpstreamConnectionTermination: true, UpstreamRetryLimitExceeded: true},
			FilterStateObjects:            map[string]*anypb.Any{"aintercept.envoy_id": strAny(t, logID), "other": strAny(t, "x")},
			TlsProperties:                 &alsdatav3.TLSProperties{TlsSniHostname: "api.anthropic.com"},
			CustomTags:                    map[string]string{"tag": "secret-ish"},
			RouteName:                     "r",
		},
		Request: &alsdatav3.HTTPRequestProperties{
			RequestMethod:    corev3.RequestMethod_POST,
			Scheme:           "https",
			Authority:        "api.anthropic.com",
			Path:             "/v1/messages?beta=true&key=sk-secret",
			UserAgent:        "claude-cli/2.1.3 (external, cli)",
			ForwardedFor:     "203.0.113.7",
			RequestId:        "client-rid-1",
			Referer:          "https://example.test/?token=abc",
			RequestBodyBytes: 4120,
			RequestHeaders:   map[string]string{"authorization": "Bearer sk-ant-secret", "cookie": "a=b"},
		},
		Response: &alsdatav3.HTTPResponseProperties{
			ResponseCode:        wrapperspb.UInt32(200),
			ResponseBodyBytes:   80211,
			ResponseCodeDetails: "via_upstream",
			ResponseHeaders:     map[string]string{"x-envoy-upstream-service-time": "812", "set-cookie": "s=t"},
		},
	}
}

// The allowlist: exactly the stdout access log's fields, plus the envoy id,
// the listener and the pod. Nothing else Envoy sends is ever written.
var wantKeys = []string{"authority", "bytes_received", "bytes_sent", "downstream_remote_address", "duration_ms",
	"envoy_id", "listener", "method", "path", "pod", "protocol", "response_flags", "start_time", "status",
	"upstream_host", "upstream_service_time", "user_agent", "x_forwarded_for", "x_request_id"}

func newLog(p *putRecorder) *envoyLog {
	return newEnvoyLog(envoyLogConfig{Pod: "envoy-7d9f-abcde", Prefix: "tel", Every: time.Hour, MaxBytes: 1 << 20,
		Put: p.put, Now: func() time.Time { return logAt.Add(2 * time.Second) }})
}

func TestEnvoyLogLineIsTheAllowlist(t *testing.T) {
	p := &putRecorder{}
	l := newLog(p)
	l.add(entry(t), "ingress_https")
	l.Close()
	if len(p.keys) != 1 || p.keys[0] != "tel/envoy-log/2026-12-09/20/4411968-envoy-7d9f-abcde.ndjson.gz" {
		t.Fatalf("keys %v", p.keys)
	}
	got := p.lines(t)
	if len(got) != 1 {
		t.Fatalf("%d lines", len(got))
	}
	line := got[0]
	var keys []string
	for k := range line {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != strings.Join(wantKeys, ",") {
		t.Errorf("keys %v\nwant %v", keys, wantKeys)
	}
	want := map[string]any{
		"start_time": "2026-12-09T20:44:09.968275Z", "method": "POST", "path": "/v1/messages", "protocol": "HTTP/2",
		"status": 200.0, "response_flags": "UC,URX", "bytes_received": 4120.0, "bytes_sent": 80211.0, "duration_ms": 1234.0,
		"upstream_service_time": "812", "x_forwarded_for": "203.0.113.7", "downstream_remote_address": "203.0.113.7",
		"user_agent": "claude-cli/2.1.3 (external, cli)", "x_request_id": "client-rid-1", "authority": "api.anthropic.com",
		"upstream_host": "198.51.100.9:443", "envoy_id": logID, "listener": "ingress_https", "pod": "envoy-7d9f-abcde",
	}
	for k, v := range want {
		if line[k] != v {
			t.Errorf("%s = %#v, want %#v", k, line[k], v)
		}
	}
	raw, _ := json.Marshal(line)
	for _, secret := range []string{"sk-secret", "sk-ant-secret", "cookie", "a=b", "s=t", "token=abc", "secret-ish", "10.0.0.2", "upstream_anthropic", "beta=true"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("the line carries %q: %s", secret, raw)
		}
	}
}

// What the access log writes for a field it doesn't have: no response (0),
// no flags ("-"), no upstream, no id.
func TestEnvoyLogLineOfALocalReply(t *testing.T) {
	p := &putRecorder{}
	l := newLog(p)
	l.add(&alsdatav3.HTTPAccessLogEntry{
		ProtocolVersion:  alsdatav3.HTTPAccessLogEntry_HTTP11,
		CommonProperties: &alsdatav3.AccessLogCommon{StartTime: timestamppb.New(logAt)},
		Request:          &alsdatav3.HTTPRequestProperties{RequestMethod: corev3.RequestMethod_GET, Authority: "nope.example.test", Path: "/x"},
	}, "ingress_override")
	l.Close()
	line := p.lines(t)[0]
	for k, v := range map[string]any{"status": 0.0, "response_flags": "-", "upstream_host": "", "envoy_id": "",
		"protocol": "HTTP/1.1", "listener": "ingress_override", "method": "GET"} {
		if line[k] != v {
			t.Errorf("%s = %#v, want %#v", k, line[k], v)
		}
	}
}

// An envoy id that isn't one, a listener name that isn't one, and values over
// their caps are never written as they came.
func TestEnvoyLogLineBounds(t *testing.T) {
	p := &putRecorder{}
	l := newLog(p)
	e := entry(t)
	e.CommonProperties.FilterStateObjects["aintercept.envoy_id"] = strAny(t, "Bearer sk-ant-secret")
	e.Request.UserAgent = strings.Repeat("u", 5000)
	e.Request.Path = "/" + strings.Repeat("p", 5000)
	l.add(e, "Listener With Spaces")
	l.Close()
	line := p.lines(t)[0]
	if line["envoy_id"] != "" || line["listener"] != "" {
		t.Errorf("envoy_id %q listener %q", line["envoy_id"], line["listener"])
	}
	if n := len(line["user_agent"].(string)); n > maxLogField {
		t.Errorf("user agent of %d", n)
	}
	if n := len(line["path"].(string)); n > maxLogPath {
		t.Errorf("path of %d", n)
	}
}

// Lines are buffered and written every interval, or as soon as the buffer
// reaches its cap; each object has a key of its own, and nothing is written
// with no lines.
func TestEnvoyLogFlushes(t *testing.T) {
	p := &putRecorder{}
	clock := logAt
	l := newEnvoyLog(envoyLogConfig{Pod: "pod", Every: time.Hour, MaxBytes: 2000, Put: p.put, Now: func() time.Time { return clock }})
	l.flush()
	if len(p.keys) != 0 {
		t.Fatalf("an empty flush wrote %v", p.keys)
	}
	for i := 0; i < 10; i++ { // about 700 bytes each: past the cap every third line
		l.add(entry(t), "ingress_https")
	}
	l.Close()
	if len(p.keys) < 3 {
		t.Fatalf("keys %v: the cap didn't flush", p.keys)
	}
	seen := map[string]bool{}
	for _, k := range p.keys {
		if seen[k] {
			t.Errorf("key %s written twice", k)
		}
		seen[k] = true
	}
	if n := len(p.lines(t)); n != 10 {
		t.Errorf("%d lines written, want 10", n)
	}
	st := l.Stats()
	if st.Lines != 10 || st.Objects != uint64(len(p.keys)) || st.Dropped != 0 {
		t.Errorf("stats %+v", st)
	}
}

// The interval flush runs on its own.
func TestEnvoyLogFlushesOnItsInterval(t *testing.T) {
	p := &putRecorder{}
	l := newEnvoyLog(envoyLogConfig{Pod: "pod", Every: 20 * time.Millisecond, MaxBytes: 1 << 20, Put: p.put})
	stop := l.start()
	l.add(entry(t), "ingress_https")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && l.Stats().Objects == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	if l.Stats().Objects == 0 {
		t.Fatal("nothing written on the interval")
	}
}

// fakeALS is Envoy's side of one access-log stream.
type fakeALS struct {
	grpc.ServerStream
	ctx  context.Context
	msgs chan *alsv3.StreamAccessLogsMessage
}

func (f *fakeALS) Context() context.Context { return f.ctx }
func (f *fakeALS) Recv() (*alsv3.StreamAccessLogsMessage, error) {
	select {
	case m, ok := <-f.msgs:
		if !ok {
			return nil, io.EOF
		}
		return m, nil
	case <-f.ctx.Done():
		return nil, f.ctx.Err()
	}
}
func (f *fakeALS) SendAndClose(*alsv3.StreamAccessLogsResponse) error { return nil }

// The stream's first message names the log (the listener: its HCM's
// log_name); every entry on it is that listener's. Non-HTTP entries are
// counted, never written.
func TestEnvoyLogStream(t *testing.T) {
	p := &putRecorder{}
	l := newLog(p)
	s := &fakeALS{ctx: context.Background(), msgs: make(chan *alsv3.StreamAccessLogsMessage, 4)}
	s.msgs <- &alsv3.StreamAccessLogsMessage{Identifier: &alsv3.StreamAccessLogsMessage_Identifier{LogName: "ingress_override"},
		LogEntries: &alsv3.StreamAccessLogsMessage_HttpLogs{HttpLogs: &alsv3.StreamAccessLogsMessage_HTTPAccessLogEntries{
			LogEntry: []*alsdatav3.HTTPAccessLogEntry{entry(t)}}}}
	s.msgs <- &alsv3.StreamAccessLogsMessage{LogEntries: &alsv3.StreamAccessLogsMessage_HttpLogs{HttpLogs: &alsv3.StreamAccessLogsMessage_HTTPAccessLogEntries{
		LogEntry: []*alsdatav3.HTTPAccessLogEntry{entry(t)}}}}
	s.msgs <- &alsv3.StreamAccessLogsMessage{LogEntries: &alsv3.StreamAccessLogsMessage_TcpLogs{TcpLogs: &alsv3.StreamAccessLogsMessage_TCPAccessLogEntries{
		LogEntry: []*alsdatav3.TCPAccessLogEntry{{}}}}}
	close(s.msgs)
	if err := l.StreamAccessLogs(s); err != nil {
		t.Fatal(err)
	}
	l.Close()
	lines := p.lines(t)
	if len(lines) != 2 || lines[0]["listener"] != "ingress_override" || lines[1]["listener"] != "ingress_override" {
		t.Errorf("lines %v", lines)
	}
	if st := l.Stats(); st.Lines != 2 || st.Skipped != 1 {
		t.Errorf("stats %+v", st)
	}
}

// Shutting down ends the open streams (Envoy keeps them open for as long as
// it runs), so the gRPC server's graceful stop isn't held up by them.
func TestEnvoyLogCloseEndsTheStreams(t *testing.T) {
	l := newLog(&putRecorder{})
	s := &fakeALS{ctx: context.Background(), msgs: make(chan *alsv3.StreamAccessLogsMessage)}
	done := make(chan error, 1)
	go func() { done <- l.StreamAccessLogs(s) }()
	time.Sleep(20 * time.Millisecond)
	l.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the stream outlived Close")
	}
}

// With no object store the lines are counted and let go.
func TestEnvoyLogWithoutAStore(t *testing.T) {
	l := newEnvoyLog(envoyLogConfig{Pod: "pod", Every: time.Hour, MaxBytes: 1 << 20})
	l.add(entry(t), "ingress_https")
	l.Close()
	if st := l.Stats(); st.Lines != 1 || st.Objects != 0 || st.Dropped != 1 {
		t.Errorf("stats %+v", st)
	}
}

// /stats (and so the stats summary) counts the envoy log's lines and objects.
func TestEnvoyLogInStats(t *testing.T) {
	l := newLog(&putRecorder{})
	l.add(entry(t), "ingress_https")
	l.Close()
	proc := events.NewProcessor(events.NewStdoutSink(discard{}), events.ProcessorConfig{})
	defer proc.Close()
	b, err := json.Marshal(statsSource{proc: proc, budget: membudget.New(1 << 20), elog: l}.doc())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"envoy_log":{"lines":1,"skipped":0,"objects":1,"dropped":0,"streams":0}`) {
		t.Errorf("/stats: %s", b)
	}
	if strings.Contains(string(b), logID) {
		t.Errorf("/stats carries a request's id: %s", b)
	}
}
