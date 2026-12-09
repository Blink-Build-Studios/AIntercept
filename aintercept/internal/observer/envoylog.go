package observer

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	alsdatav3 "github.com/envoyproxy/go-control-plane/envoy/data/accesslog/v3"
	alsv3 "github.com/envoyproxy/go-control-plane/envoy/service/accesslog/v3"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/extproc"
)

// Envoy's access log in the object store (docs/MCP.md, envoy_log and
// trace_call; docs/PIPELINE.md §2.3). Envoy sends each request's access-log
// entry to the observer in its pod over its gRPC access-log service
// (envoy.access_loggers.http_grpc, to the observer's gRPC server on
// localhost, the one its ext_proc filters use), beside the stdout line it
// still writes. The observer keeps only the stdout line's fields (envoyLogLine,
// deny by default), plus the id Envoy generated for the request (the call's
// calls.envoy_id), the listener and the pod, and writes them, gzipped NDJSON,
// through the writer and its spool to
//
//	<prefix>/envoy-log/<YYYY-MM-DD>/<HH>/<MMSSmmm>-<pod>.ndjson.gz
//
// every OBSERVER_ENVOY_LOG_SECONDS (default 60) or as soon as 4 MiB of lines
// are buffered, named by when it's written. The bucket's lifecycle expires the
// prefix with the raw files. Envoy never waits on it: its gRPC logger buffers
// and drops when the observer is away, and nothing about a request depends on
// it.

// envoyLogLine is one access-log line as stored: the fields of the stdout
// access-log format, by the same rules (the path without its query string),
// and nothing else.
type envoyLogLine struct {
	StartTime     string `json:"start_time"`     // %START_TIME%, RFC 3339 UTC
	Method        string `json:"method"`         // %REQ(:METHOD)%
	Path          string `json:"path"`           // %PATH(WQ:ORIG_OR_PATH)%: no query string
	Protocol      string `json:"protocol"`       // %PROTOCOL%
	Status        uint32 `json:"status"`         // %RESPONSE_CODE%: 0 when none was sent
	ResponseFlags string `json:"response_flags"` // %RESPONSE_FLAGS%: short codes, comma-separated, "-" for none
	BytesReceived uint64 `json:"bytes_received"` // %BYTES_RECEIVED%: the request body
	BytesSent     uint64 `json:"bytes_sent"`     // %BYTES_SENT%: the response body
	DurationMS    int64  `json:"duration_ms"`    // %DURATION%
	// %RESP(X-ENVOY-UPSTREAM-SERVICE-TIME)%: the upstream's own, when it
	// sends one (Envoy's are suppressed).
	UpstreamServiceTime string `json:"upstream_service_time"`
	XForwardedFor       string `json:"x_forwarded_for"` // %REQ(X-FORWARDED-FOR)% (the transparent listener's line)
	// %DOWNSTREAM_REMOTE_ADDRESS_WITHOUT_PORT% (the override listener's line):
	// the client as Envoy decided it.
	DownstreamRemoteAddress string `json:"downstream_remote_address"`
	UserAgent               string `json:"user_agent"`    // %REQ(USER-AGENT)%
	XRequestID              string `json:"x_request_id"`  // %REQ(X-REQUEST-ID)%: the client's own, when it sent one
	Authority               string `json:"authority"`     // %REQ(:AUTHORITY)%
	UpstreamHost            string `json:"upstream_host"` // %UPSTREAM_HOST%
	// EnvoyID is the id Envoy generated for the request
	// (%FILTER_STATE(aintercept.envoy_id)%): the call's calls.envoy_id.
	EnvoyID string `json:"envoy_id"`
	// Listener is the log's name: the HTTP connection manager it came from
	// (ingress_https, the transparent listener; ingress_override).
	Listener string `json:"listener"`
	Pod      string `json:"pod"`
}

// Caps on what one line holds.
const (
	maxLogPath  = 2048
	maxLogField = 512
)

// envoyLogKey is where a pod's envoy log object written at `at` goes.
func envoyLogKey(prefix, pod string, at time.Time) string {
	p := strings.Trim(prefix, "/")
	if p != "" {
		p += "/"
	}
	at = at.UTC()
	return fmt.Sprintf("%senvoy-log/%s/%02d%02d%03d-%s.ndjson.gz", p, at.Format("2006-01-02/15"),
		at.Minute(), at.Second(), at.Nanosecond()/1e6, pod)
}

type envoyLogConfig struct {
	Pod, Prefix string
	// Every is how often buffered lines are written; MaxBytes writes them as
	// soon as that many are buffered.
	Every    time.Duration
	MaxBytes int
	// Put writes one object (an events.ObjectStream's Put); nil: no store,
	// the lines are counted and let go.
	Put func(key string, body []byte) error
	Now func() time.Time
}

// EnvoyLogStats is the envoy log's part of /stats.
type EnvoyLogStats struct {
	// Lines: access-log lines received; Skipped: entries that aren't an HTTP
	// request's (TCP); Objects: objects written; Dropped: lines not written
	// (no store, or the writer refused them).
	Lines   uint64 `json:"lines"`
	Skipped uint64 `json:"skipped"`
	Objects uint64 `json:"objects"`
	Dropped uint64 `json:"dropped"`
	Streams int    `json:"streams"`
}

// envoyLog is the observer's gRPC access-log service.
type envoyLog struct {
	alsv3.UnimplementedAccessLogServiceServer
	cfg envoyLogConfig

	mu      sync.Mutex
	buf     bytes.Buffer
	pending uint64 // lines in buf
	lastKey time.Time
	stats   EnvoyLogStats
	closing chan struct{}
	closed  bool
}

func newEnvoyLog(cfg envoyLogConfig) *envoyLog {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = 4 << 20
	}
	return &envoyLog{cfg: cfg, closing: make(chan struct{})}
}

// start writes the buffered lines every cfg.Every until the returned stop.
func (l *envoyLog) start() func() {
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		t := time.NewTicker(l.cfg.Every)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				l.flush()
			}
		}
	}()
	return func() { close(done); <-stopped }
}

// StreamAccessLogs takes one of Envoy's access-log streams (one per worker
// thread and logger, open for as long as Envoy runs). It ends with Close.
func (l *envoyLog) StreamAccessLogs(stream alsv3.AccessLogService_StreamAccessLogsServer) error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.stats.Streams++
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.stats.Streams--
		l.mu.Unlock()
	}()
	msgs := make(chan *alsv3.StreamAccessLogsMessage)
	errs := make(chan error, 1)
	go func() {
		for {
			m, err := stream.Recv()
			if err != nil {
				errs <- err
				return
			}
			select {
			case msgs <- m:
			case <-l.closing:
				return
			}
		}
	}()
	listener := ""
	for {
		select {
		case <-l.closing:
			return nil
		case <-errs:
			return nil // Envoy closed or reset it: nothing to answer
		case m := <-msgs:
			if id := m.GetIdentifier(); id != nil {
				listener = id.GetLogName()
			}
			for _, e := range m.GetHttpLogs().GetLogEntry() {
				l.add(e, listener)
			}
			if n := len(m.GetTcpLogs().GetLogEntry()); n > 0 {
				l.mu.Lock()
				l.stats.Skipped += uint64(n)
				l.mu.Unlock()
			}
		}
	}
}

// add buffers one entry's line, and writes the buffer once it's at its cap.
func (l *envoyLog) add(e *alsdatav3.HTTPAccessLogEntry, listener string) {
	b, err := json.Marshal(lineOf(e, listener, l.cfg.Pod))
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stats.Lines++
	l.buf.Write(b)
	l.buf.WriteByte('\n')
	l.pending++
	if l.buf.Len() >= l.cfg.MaxBytes {
		l.flushLocked()
	}
}

func (l *envoyLog) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.flushLocked()
}

// flushLocked writes the buffered lines as one object. Called with mu held.
func (l *envoyLog) flushLocked() {
	if l.pending == 0 {
		return
	}
	n := l.pending
	defer func() { l.buf.Reset(); l.pending = 0 }()
	if l.cfg.Put == nil {
		l.stats.Dropped += n
		return
	}
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	_, _ = zw.Write(l.buf.Bytes())
	_ = zw.Close()
	at := l.cfg.Now().UTC().Truncate(time.Millisecond)
	if !at.After(l.lastKey) { // a key of its own: two writes in one millisecond
		at = l.lastKey.Add(time.Millisecond)
	}
	l.lastKey = at
	if err := l.cfg.Put(envoyLogKey(l.cfg.Prefix, l.cfg.Pod, at), z.Bytes()); err != nil {
		l.stats.Dropped += n
		slog.Warn("envoy log lines not written", "lines", n, "err", err)
		return
	}
	l.stats.Objects++
}

// Close ends the open streams and writes what's buffered.
func (l *envoyLog) Close() {
	l.mu.Lock()
	if !l.closed {
		l.closed = true
		close(l.closing)
	}
	l.flushLocked()
	l.mu.Unlock()
}

// Stats is the envoy log's counters.
func (l *envoyLog) Stats() EnvoyLogStats {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.stats
}

// lineOf is an entry's line: the allowlisted fields only.
func lineOf(e *alsdatav3.HTTPAccessLogEntry, listener, pod string) envoyLogLine {
	c, req, resp := e.GetCommonProperties(), e.GetRequest(), e.GetResponse()
	path := req.GetOriginalPath()
	if path == "" {
		path = req.GetPath()
	}
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i] // as the stdout format's PATH(WQ): a query can carry a credential
	}
	line := envoyLogLine{
		Method:                  methodOf(req.GetRequestMethod()),
		Path:                    capped(path, maxLogPath),
		Protocol:                protocolOf(e.GetProtocolVersion()),
		Status:                  resp.GetResponseCode().GetValue(),
		ResponseFlags:           flagsOf(c.GetResponseFlags()),
		BytesReceived:           req.GetRequestBodyBytes(),
		BytesSent:               resp.GetResponseBodyBytes(),
		UpstreamServiceTime:     capped(resp.GetResponseHeaders()["x-envoy-upstream-service-time"], maxLogField),
		XForwardedFor:           capped(req.GetForwardedFor(), maxLogField),
		DownstreamRemoteAddress: hostOf(c.GetDownstreamRemoteAddress()),
		UserAgent:               capped(req.GetUserAgent(), maxLogField),
		XRequestID:              capped(req.GetRequestId(), maxLogField),
		Authority:               capped(req.GetAuthority(), maxLogField),
		UpstreamHost:            addrOf(c.GetUpstreamRemoteAddress()),
		Listener:                nameOf(listener),
		Pod:                     pod,
	}
	if t := c.GetStartTime(); t != nil {
		line.StartTime = t.AsTime().UTC().Format(time.RFC3339Nano)
	}
	if d := c.GetDuration(); d != nil {
		line.DurationMS = d.AsDuration().Milliseconds()
	} else if d := c.GetTimeToLastDownstreamTxByte(); d != nil {
		line.DurationMS = d.AsDuration().Milliseconds()
	}
	if a := c.GetFilterStateObjects()[extproc.EnvoyIDFilterState]; a != nil {
		var s wrapperspb.StringValue
		if a.UnmarshalTo(&s) == nil && extproc.ValidEnvoyID(s.GetValue()) {
			line.EnvoyID = s.GetValue()
		}
	}
	return line
}

func capped(s string, n int) string {
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "")
	}
	return s
}

// nameOf is a listener's log name when it is one ([a-z0-9_], 64 at most).
func nameOf(s string) string {
	if s == "" || len(s) > 64 {
		return ""
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return ""
		}
	}
	return s
}

func methodOf(m corev3.RequestMethod) string {
	if m == corev3.RequestMethod_METHOD_UNSPECIFIED {
		return ""
	}
	return m.String()
}

func protocolOf(p alsdatav3.HTTPAccessLogEntry_HTTPVersion) string {
	switch p {
	case alsdatav3.HTTPAccessLogEntry_HTTP10:
		return "HTTP/1.0"
	case alsdatav3.HTTPAccessLogEntry_HTTP11:
		return "HTTP/1.1"
	case alsdatav3.HTTPAccessLogEntry_HTTP2:
		return "HTTP/2"
	case alsdatav3.HTTPAccessLogEntry_HTTP3:
		return "HTTP/3"
	}
	return ""
}

func addrOf(a *corev3.Address) string {
	s := a.GetSocketAddress()
	if s == nil || s.GetAddress() == "" {
		return ""
	}
	return net.JoinHostPort(s.GetAddress(), strconv.FormatUint(uint64(s.GetPortValue()), 10))
}

func hostOf(a *corev3.Address) string { return a.GetSocketAddress().GetAddress() }

// flagsOf is %RESPONSE_FLAGS%: Envoy's short codes, in its order.
func flagsOf(f *alsdatav3.ResponseFlags) string {
	if f == nil {
		return "-"
	}
	var out []string
	for _, x := range []struct {
		on   bool
		code string
	}{
		{f.GetFailedLocalHealthcheck(), "LH"}, {f.GetNoHealthyUpstream(), "UH"}, {f.GetUpstreamRequestTimeout(), "UT"},
		{f.GetLocalReset(), "LR"}, {f.GetUpstreamRemoteReset(), "UR"}, {f.GetUpstreamConnectionFailure(), "UF"},
		{f.GetUpstreamConnectionTermination(), "UC"}, {f.GetUpstreamOverflow(), "UO"}, {f.GetNoRouteFound(), "NR"},
		{f.GetDelayInjected(), "DI"}, {f.GetFaultInjected(), "FI"}, {f.GetRateLimited(), "RL"},
		{f.GetUnauthorizedDetails() != nil, "UAEX"}, {f.GetRateLimitServiceError(), "RLSE"},
		{f.GetDownstreamConnectionTermination(), "DC"}, {f.GetUpstreamRetryLimitExceeded(), "URX"},
		{f.GetStreamIdleTimeout(), "SI"}, {f.GetInvalidEnvoyRequestHeaders(), "IH"},
		{f.GetDownstreamProtocolError(), "DPE"}, {f.GetUpstreamMaxStreamDurationReached(), "UMSDR"},
		{f.GetResponseFromCacheFilter(), "RFCF"}, {f.GetNoFilterConfigFound(), "NFCF"}, {f.GetDurationTimeout(), "DT"},
		{f.GetUpstreamProtocolError(), "UPE"}, {f.GetNoClusterFound(), "NC"}, {f.GetOverloadManager(), "OM"},
		{f.GetDnsResolutionFailure(), "DF"}, {f.GetDownstreamRemoteReset(), "DR"},
	} {
		if x.on {
			out = append(out, x.code)
		}
	}
	if len(out) == 0 {
		return "-"
	}
	return strings.Join(out, ",")
}
