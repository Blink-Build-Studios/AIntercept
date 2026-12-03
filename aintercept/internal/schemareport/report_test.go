package schemareport

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// sampleLine builds a schema-sample NDJSON line like the observer emits.
func sampleLine(ts int64, host, method, path string, status int, reason, reqSkeleton string) []byte {
	m := map[string]interface{}{
		"timestamp_ns": ts,
		"host":         host,
		"method":       method,
		"path":         path,
		"status":       status,
		"schema_fingerprint": map[string]interface{}{
			"reason": reason,
			"request": map[string]interface{}{
				"byte_len": len(reqSkeleton),
				"kind":     "json",
				"skeleton": json.RawMessage(reqSkeleton),
			},
		},
	}
	b, _ := json.Marshal(m)
	return b
}

func TestAggregator_GroupsAndCounts(t *testing.T) {
	agg := NewAggregator(false, 0)
	agg.Add(sampleLine(100, "api.x.com", "POST", "/v1/infer", 200, "no_usage", `{"model":"str(<=64)"}`))
	agg.Add(sampleLine(200, "api.x.com", "POST", "/v1/infer", 200, "no_usage", `{"model":"str(<=64)"}`))
	agg.Add(sampleLine(300, "api.y.com", "POST", "/other", 500, "no_model,no_usage", `{"q":"str(<=8)"}`))
	r := agg.Finish()

	if len(r.Endpoints) != 2 {
		t.Fatalf("want 2 endpoints, got %d", len(r.Endpoints))
	}
	// Busiest first.
	if r.Endpoints[0].Path != "/v1/infer" || r.Endpoints[0].Count != 2 {
		t.Fatalf("busiest endpoint wrong: %+v", r.Endpoints[0])
	}
	// The two identical request skeletons fold to a single variant with count 2.
	if len(r.Endpoints[0].RequestShapes) != 1 || r.Endpoints[0].RequestShapes[0].Count != 2 {
		t.Fatalf("skeleton folding wrong: %+v", r.Endpoints[0].RequestShapes)
	}
	if r.WatermarkNS != 300 {
		t.Fatalf("watermark = %d, want 300", r.WatermarkNS)
	}
	if r.SamplesScanned != 3 {
		t.Fatalf("samples scanned = %d, want 3", r.SamplesScanned)
	}
}

func TestAggregator_SinceFiltersOld(t *testing.T) {
	agg := NewAggregator(false, 150)
	if agg.Add(sampleLine(100, "h", "POST", "/p", 200, "no_usage", `{"a":"int"}`)) {
		t.Fatal("sample at/<=since must be skipped")
	}
	if !agg.Add(sampleLine(200, "h", "POST", "/p", 200, "no_usage", `{"a":"int"}`)) {
		t.Fatal("newer sample must be included")
	}
	r := agg.Finish()
	if r.SamplesScanned != 1 || r.WatermarkNS != 200 {
		t.Fatalf("since filter wrong: scanned=%d watermark=%d", r.SamplesScanned, r.WatermarkNS)
	}
}

func TestAggregator_RedactKeysScrubsKeys(t *testing.T) {
	// A sensitive-looking KEY; with redactKeys it must not survive into the report.
	agg := NewAggregator(true, 0)
	agg.Add(sampleLine(1, "h", "POST", "/p", 200, "no_usage",
		`{"user_email_alice@x.com":"str(<=64)","n":"int"}`))
	r := agg.Finish()
	b, _ := json.Marshal(r)
	if bytes.Contains(b, []byte("user_email_alice@x.com")) {
		t.Fatalf("redact-keys failed, key leaked into report: %s", b)
	}
	// Structure preserved: there should be a bucketed key.
	if !bytes.Contains(b, []byte("key(")) {
		t.Fatalf("redacted report should carry bucketed keys: %s", b)
	}
}

func TestAggregator_SkipsMalformedAndNoFingerprint(t *testing.T) {
	agg := NewAggregator(false, 0)
	if agg.Add([]byte("not json")) {
		t.Fatal("malformed line must be skipped")
	}
	if agg.Add([]byte(`{"host":"h","timestamp_ns":1}`)) {
		t.Fatal("line without fingerprint must be skipped")
	}
	if agg.Finish().SamplesScanned != 0 {
		t.Fatal("nothing should have been counted")
	}
}

// ── fake S3 for Scan ───────────────────────────────────────────────────────────

type fakeS3 struct {
	objects map[string][]byte // key -> raw (gzipped) bytes
	mtimes  map[string]time.Time
}

func (f *fakeS3) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	var contents []s3types.Object
	for k := range f.objects {
		if in.Prefix != nil && !strings.HasPrefix(k, *in.Prefix) {
			continue
		}
		mt := f.mtimes[k]
		contents = append(contents, s3types.Object{Key: aws.String(k), LastModified: aws.Time(mt)})
	}
	return &s3.ListObjectsV2Output{Contents: contents, IsTruncated: aws.Bool(false)}, nil
}

func (f *fakeS3) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	raw := f.objects[*in.Key]
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(raw))}, nil
}

func gz(lines ...[]byte) []byte {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	for _, l := range lines {
		gw.Write(l)
		gw.Write([]byte("\n"))
	}
	gw.Close()
	return buf.Bytes()
}

func TestScan_ReadsGzippedObjectsAndFolds(t *testing.T) {
	f := &fakeS3{
		objects: map[string][]byte{
			"schema-samples/a.ndjson.gz": gz(
				sampleLine(10, "h", "POST", "/p", 200, "no_usage", `{"a":"int"}`),
				sampleLine(20, "h", "POST", "/p", 200, "no_usage", `{"a":"int"}`),
			),
			"schema-samples/b.ndjson.gz": gz(
				sampleLine(30, "h2", "POST", "/q", 404, "no_model,no_usage", `{"b":"str(<=8)"}`),
			),
			"other-prefix/c.ndjson.gz": gz(sampleLine(40, "zzz", "GET", "/z", 200, "no_usage", `{}`)),
		},
		mtimes: map[string]time.Time{
			"schema-samples/a.ndjson.gz": time.Unix(0, 25),
			"schema-samples/b.ndjson.gz": time.Unix(0, 35),
			"other-prefix/c.ndjson.gz":   time.Unix(0, 45),
		},
	}
	agg := NewAggregator(false, 0)
	n, err := Scan(context.Background(), f, ScanConfig{Bucket: "bkt", Prefix: "schema-samples", SinceNS: 0}, agg)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("read %d objects, want 2 (other-prefix excluded)", n)
	}
	r := agg.Finish()
	if r.SamplesScanned != 3 {
		t.Fatalf("samples = %d, want 3", r.SamplesScanned)
	}
	// "zzz" host from other-prefix must not appear.
	b, _ := json.Marshal(r)
	if bytes.Contains(b, []byte("zzz")) {
		t.Fatal("scan read outside its prefix")
	}
}

func TestScan_SinceSkipsOldObjectsByMtime(t *testing.T) {
	f := &fakeS3{
		objects: map[string][]byte{
			"schema-samples/old.ndjson.gz": gz(sampleLine(10, "h", "POST", "/p", 200, "no_usage", `{"a":"int"}`)),
			"schema-samples/new.ndjson.gz": gz(sampleLine(100, "h", "POST", "/p", 200, "no_usage", `{"a":"int"}`)),
		},
		mtimes: map[string]time.Time{
			"schema-samples/old.ndjson.gz": time.Unix(0, 15),
			"schema-samples/new.ndjson.gz": time.Unix(0, 105),
		},
	}
	agg := NewAggregator(false, 50) // cursor between the two
	n, err := Scan(context.Background(), f, ScanConfig{Bucket: "bkt", Prefix: "schema-samples", SinceNS: 50}, agg)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("read %d objects, want 1 (old skipped by mtime)", n)
	}
	if agg.Finish().SamplesScanned != 1 {
		t.Fatal("old sample should not be counted")
	}
}

func TestNormalizePath(t *testing.T) {
	cases := map[string]string{
		"/backend-api/ps/plugins/list?scope=GLOBAL&limit=200&pageToken=eyJzY29w":               "/backend-api/ps/plugins/list",
		"/api/oauth/organizations/00000000-0000-4000-8000-0000000000a1/skills/list-skills?x=1": "/api/oauth/organizations/{id}/skills/list-skills",
		"/api/eval/sdk-zAZezfDKGoZuXXKe":                                                       "/api/eval/sdk-zAZezfDKGoZuXXKe",
		"/v1/messages?beta=true":                                                               "/v1/messages",
		"/api/event_logging/v2/batch#tengu_api_success":                                        "/api/event_logging/v2/batch#tengu_api_success",
		"/v1beta/models/gemini-2.5-pro:generateContent":                                        "/v1beta/models/gemini-2.5-pro:generateContent",
	}
	for in, want := range cases {
		if got := NormalizePath(in); got != want {
			t.Errorf("NormalizePath(%q) = %q, want %q", in, got, want)
		}
	}
}

// Samples are placed on the report's lists by the current endpoint catalog,
// whatever the observer that took them knew: unrecognized first, then backlog,
// then client events; an ignored endpoint at a reviewed shape is counted but
// not listed. Known endpoints carry their catalog entry and the shapes seen.
func TestAggregator_Lists(t *testing.T) {
	lines := [][]byte{
		sampleLine(1, "api.anthropic.com", "POST", "/v1/code/sessions/00000000-0000-4000-8000-0000000000a1/worker/heartbeat", 200, "no_model,no_usage", `{"a":"int"}`),
		sampleLine(2, "api.anthropic.com", "POST", "/v1/code/sessions/00000000-0000-4000-8000-0000000000a2/worker/heartbeat", 200, "no_model,no_usage", `{"a":"int","b":"int"}`),
		sampleLine(3, "api.x.example", "POST", "/v1/infer", 200, "no_model,no_usage", `{}`),
		sampleLine(4, "api.anthropic.com", "POST", "/api/event_logging/v2/batch#tengu_x", 200, "new_client_event", `{}`),
		// The health check's request has no body: its reviewed shape is the
		// response's alone, so this request body makes it a changed shape.
		sampleLine(5, "claude.ai", "GET", "/edge-api/client-health/check", 200, "no_model,no_usage", `{"unexpected":"str(<=8)"}`),
	}
	agg := NewAggregator(false, 0)
	for _, l := range lines {
		agg.Add(l)
	}
	r := agg.Finish()
	want := map[string]int{"backlog": 2, "unrecognized": 1, "client_event": 1, "ignored_shape_changed": 1}
	for k, v := range want {
		if r.ByStatus[k] != v {
			t.Errorf("ByStatus[%s] = %d, want %d (%v)", k, r.ByStatus[k], v, r.ByStatus)
		}
	}
	order := []string{}
	for _, ep := range r.Endpoints {
		order = append(order, ep.Status)
	}
	if strings.Join(order, ",") != "unrecognized,ignored_shape_changed,backlog,client_event" {
		t.Fatalf("lists out of order: %v", order)
	}
	bl := r.Endpoints[2]
	if bl.CatalogID != "anthropic.session_worker" || bl.Channel != "session" || bl.Note == "" || bl.Count != 2 || len(bl.Shapes) != 2 {
		t.Fatalf("backlog endpoint: %+v", bl)
	}
	if r.Endpoints[0].CatalogID != "" || len(r.Endpoints[0].Shapes) != 1 {
		t.Fatalf("unrecognized endpoint: %+v", r.Endpoints[0])
	}
}

// An ignored endpoint's sample at a reviewed shape is counted as "ignored"
// and left off the lists.
func TestAggregator_IgnoredAtReviewedShape(t *testing.T) {
	agg := NewAggregator(false, 0)
	// The CDN trace's reviewed shape: no request body, a text response.
	m := map[string]interface{}{
		"timestamp_ns": 1, "host": "claude.ai", "method": "GET", "path": "/cdn-cgi/trace", "status": 200,
		"schema_fingerprint": map[string]interface{}{"reason": "no_model,no_usage", "response": map[string]interface{}{"byte_len": 10, "kind": "text"}},
	}
	b, _ := json.Marshal(m)
	agg.Add(b)
	r := agg.Finish()
	if r.ByStatus["ignored"] != 1 || len(r.Endpoints) != 0 {
		t.Fatalf("want the CDN trace counted as ignored and not listed, got %v, %d endpoints", r.ByStatus, len(r.Endpoints))
	}
}

// A stream's shape folds by its framing and its event or message types: a
// new event type is a variant of its own; --redact-keys scrubs the types and
// the keys inside them.
func TestAggregator_Streams(t *testing.T) {
	line := func(events string) []byte {
		b, _ := json.Marshal(map[string]any{
			"timestamp_ns": 1, "host": "h", "method": "POST", "path": "/s", "status": 200,
			"schema_fingerprint": map[string]any{"reason": "no_model", "response": map[string]any{
				"kind": "sse", "events": json.RawMessage(events)}},
		})
		return b
	}
	for _, redact := range []bool{false, true} {
		a := NewAggregator(redact, 0)
		a.Add(line(`{"start":[{"secret_key":"int"}]}`))
		a.Add(line(`{"start":[{"secret_key":"int"}]}`))
		a.Add(line(`{"start":[{"secret_key":"int"}],"stop":[{}]}`))
		rep := a.Finish()
		got := rep.Endpoints[0].ResponseShapes
		if len(got) != 2 || got[0].Count+got[1].Count != 3 {
			t.Fatalf("redact=%v: want 2 variants of 3 samples, got %+v", redact, got)
		}
		b, _ := json.Marshal(rep)
		if has := bytes.Contains(b, []byte("secret_key")) || bytes.Contains(b, []byte(`"start"`)); has == redact {
			t.Fatalf("redact=%v: keys and types in the report: %v", redact, has)
		}
	}
}

// A framed protobuf body's messages fold the same way.
func TestAggregator_ProtobufFraming(t *testing.T) {
	line := func(framing string) []byte {
		b, _ := json.Marshal(map[string]any{
			"timestamp_ns": 1, "host": "h", "method": "POST", "path": "/p", "status": 200,
			"schema_fingerprint": map[string]any{"reason": "no_model", "request": map[string]any{
				"kind": "protobuf", "framing": framing, "messages": map[string]any{"message": []any{map[string]any{"1": "varint"}}}}},
		})
		return b
	}
	a := NewAggregator(false, 0)
	a.Add(line("grpc"))
	a.Add(line("connect"))
	got := a.Finish().Endpoints[0].RequestShapes
	if len(got) != 2 || got[0].Framing == "" || got[0].Messages == nil {
		t.Fatalf("want a variant per framing, with its messages: %+v", got)
	}
}
