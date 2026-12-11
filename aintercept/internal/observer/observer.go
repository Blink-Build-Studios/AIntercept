// observer is the Go telemetry consumer. It runs an Envoy ext_proc gRPC server,
// acks every message immediately, and processes observations off the request
// path via a bounded, drop-on-overflow buffer. v0 prints newline-delimited JSON
// events to stdout; the sink is pluggable for a future durable (S3) sink.
//
// Design constraints honored here:
//   - Non-blocking: the request path never waits on processing or the sink.
//   - Horizontally scalable, no sticky routing: each instance is self-contained
//     and tags events with its instance ID and a globally-unique correlation ID.
//   - Fail-shed, loudly: a full buffer drops events and raises alarms rather
//     than stalling traffic.
package observer

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	alsv3 "github.com/envoyproxy/go-control-plane/envoy/service/accesslog/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/extproc"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/identity"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/interceptor"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/membudget"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/override"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/probe"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/records"
)

func Run() {
	// Structured JSON logs to STDERR (telemetry events go to stdout via StdoutSink,
	// so the two streams stay cleanly separated). Level is INFO by default,
	// overridable via OBSERVER_LOG_LEVEL (debug|info|warn|error). Every log line the
	// observer emits is a JSON object so logs are machine-parseable in aggregation.
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
		Level: logLevel(os.Getenv("OBSERVER_LOG_LEVEL")),
	})))

	grpcAddr := envDefault("OBSERVER_GRPC_LISTEN", "0.0.0.0:9000")
	httpAddr := envDefault("OBSERVER_HTTP_LISTEN", "0.0.0.0:9001")
	instanceID := envDefault("OBSERVER_INSTANCE", defaultInstanceID())
	bufferSize := envInt("OBSERVER_BUFFER_SIZE", 8192)
	bodyPreviewCap := envInt("DEV_BODY_PREVIEW_CAP", 256)
	devLogBodies := os.Getenv("DEV_LOG_BODIES") == "true"
	// The deployment's interception mode: content-free (metadata only, the
	// default) or full (every request and response body is recorded too).
	interceptionMode := envDefault("INTERCEPTION_MODE", "content-free")
	if interceptionMode != "content-free" && interceptionMode != "full" {
		fatal("INTERCEPTION_MODE must be content-free or full", "got", interceptionMode)
	}
	captureFullBodies := interceptionMode == "full"
	captureFile := os.Getenv("OBSERVER_CAPTURE_FILE") // e.g. /data/events.ndjson

	slog.Info("interception mode", "mode", interceptionMode)
	if devLogBodies {
		slog.Warn("DEV_LOG_BODIES enabled: bounded response-body previews are printed to the log (a debugging aid)",
			"body_preview_cap", bodyPreviewCap)
	}

	// Build the sink topology. Two tiers:
	//   bodyStripped — receive Event.ForStdout() (no bodies): stdout, and the
	//                  raw files in content-free mode.
	//   full         — receive the complete event, including BodyB64 in full
	//                  interception mode: the capture file, and the raw files
	//                  in full mode.
	stdoutSink := events.NewStdoutSink(os.Stdout)
	var sink events.Sink = stdoutSink

	var bodyStripped = []events.Sink{stdoutSink}
	var full []events.Sink

	var fileSink *events.FileSink
	if captureFile != "" {
		fs, err := events.NewFileSink(captureFile)
		if err != nil {
			fatal("capture file open failed", "path", captureFile, "err", err)
		}
		fileSink = fs
		full = append(full, fileSink) // the ONLY sink besides the raw files that may receive full bodies
		slog.Info("capturing full-fidelity events to file", "path", captureFile)
	}

	// The writer: the one way to object storage (or the local directory). It
	// seals on a ticker and a byte cap into an on-disk spool and uploads from
	// there, retrying until the store accepts each file (docs/PIPELINE.md §2.1).
	bucket := os.Getenv("OBSERVER_S3_BUCKET")
	localDir := os.Getenv("OBSERVER_LOCAL_DIR")
	var writer *events.Writer
	var targets []events.Target
	// The raw files go to the bucket, else the local directory.
	rawTarget, rawPrefix := "", ""
	switch {
	case bucket != "":
		rawTarget, rawPrefix = "s3", os.Getenv("OBSERVER_S3_PREFIX")
	case localDir != "":
		rawTarget = "local"
	}
	spoolDir := envDefault("OBSERVER_SPOOL_DIR", filepath.Join(os.TempDir(), "aintercept-spool"))
	if bucket != "" {
		// On AWS, leave the keys unset to use IRSA or Pod Identity; on
		// DigitalOcean Spaces (or MinIO), set OBSERVER_S3_ENDPOINT + static keys.
		t, err := events.NewS3Target(context.Background(), "s3", events.S3TargetConfig{
			Bucket:          bucket,
			Region:          os.Getenv("OBSERVER_S3_REGION"),
			Endpoint:        os.Getenv("OBSERVER_S3_ENDPOINT"),
			AccessKeyID:     os.Getenv("OBSERVER_S3_ACCESS_KEY_ID"),
			SecretAccessKey: os.Getenv("OBSERVER_S3_SECRET_ACCESS_KEY"),
			ForcePathStyle:  os.Getenv("OBSERVER_S3_FORCE_PATH_STYLE") == "true",
		})
		if err != nil {
			fatal("s3 target init failed", "err", err)
		}
		targets = append(targets, t)
		slog.Info("object store enabled",
			"bucket", bucket,
			"region", os.Getenv("OBSERVER_S3_REGION"),
			"endpoint", os.Getenv("OBSERVER_S3_ENDPOINT"))
	}
	if localDir != "" {
		t, err := events.NewDirTarget("local", localDir)
		if err != nil {
			fatal("local target init failed", "dir", localDir, "err", err)
		}
		targets = append(targets, t)
		slog.Info("local directory enabled", "dir", localDir)
	}
	if len(targets) > 0 {
		w, err := events.NewWriter(events.WriterConfig{
			SpoolDir:      spoolDir,
			SpoolMaxBytes: int64(envInt("OBSERVER_SPOOL_MAX_BYTES", 0)),
			FlushEvery:    time.Duration(envInt("OBSERVER_S3_MAX_AGE_SECONDS", 10)) * time.Second,
			UploadTimeout: time.Duration(envInt("OBSERVER_UPLOAD_TIMEOUT_SECONDS", 0)) * time.Second,
			Targets:       targets,
		})
		if err != nil {
			fatal("writer init failed", "spool", spoolDir, "err", err)
		}
		writer = w
		slog.Info("writer enabled", "spool", spoolDir, "flush_every_seconds", envInt("OBSERVER_S3_MAX_AGE_SECONDS", 10))
	}

	// The raw files (docs/PIPELINE.md §2.1): every record and each completed
	// call's rows (with bodies only in full mode), one stream per pod under
	// <prefix>/raw/, written at 8 MiB or every 30 s; the workers load them.
	// From the full rows when bodies are recorded, else from the body-stripped
	// ones.
	budget := setupMemory()
	// Decoded bodies count against the same budget, and a decode stops where
	// it has no room (events.SetDecodeBudget).
	events.SetDecodeBudget(budget)
	var recordsSink *records.Sink
	if writer != nil {
		raw := writer.NewStream(events.StreamConfig{Target: rawTarget, Key: records.RawKey(rawPrefix, instanceID),
			Members: true, AtUpload: true, ContentType: "application/gzip",
			MaxBytes: envInt("OBSERVER_RAW_FLUSH_BYTES", 8<<20),
			MaxAge:   time.Duration(envInt("OBSERVER_RAW_FLUSH_SECONDS", 30)) * time.Second})
		slog.Info("raw files enabled", "prefix", records.RawPrefix(rawPrefix),
			"flush_bytes", envInt("OBSERVER_RAW_FLUSH_BYTES", 8<<20), "flush_seconds", envInt("OBSERVER_RAW_FLUSH_SECONDS", 30))
		recordsSink = records.NewSink(records.SinkConfig{Raw: raw, Budget: budget,
			Incarnation: records.NewIncarnation(instanceID), Content: captureFullBodies,
			MaxAge: time.Duration(envInt("OBSERVER_S3_MAX_AGE_SECONDS", 10)) * time.Second})
		if captureFullBodies {
			full = append(full, recordsSink)
		} else {
			bodyStripped = append(bodyStripped, recordsSink)
		}
		go recordsSink.Run(context.Background())
	}
	if captureFullBodies && fileSink == nil && recordsSink == nil {
		fatal("INTERCEPTION_MODE=full needs OBSERVER_CAPTURE_FILE, OBSERVER_S3_BUCKET or OBSERVER_LOCAL_DIR to write bodies to; never stdout")
	}
	if captureFullBodies && recordsSink != nil {
		slog.Info("full interception: request and response bodies are recorded in the raw files")
	}

	if len(full) > 0 || len(bodyStripped) > 1 {
		sink = events.NewMultiSink(bodyStripped, full)
	}

	// Unrecognized-shape sampling sink. When the durable S3 sink is on (and sampling
	// isn't explicitly disabled), structure-only fingerprints of transactions we did
	// NOT fully recognize are written to the SAME bucket under a schema-samples/
	// prefix — apart from normal telemetry so a new provider/schema is easy to find
	// and process without touching the main stream. Fingerprints carry no content.
	var schemaSink *events.S3Sink
	schemaSamplingOn := bucket != "" && os.Getenv("OBSERVER_SCHEMA_SAMPLING") != "false"
	if schemaSamplingOn {
		basePrefix := strings.Trim(os.Getenv("OBSERVER_S3_PREFIX"), "/")
		samplePrefix := "schema-samples"
		if basePrefix != "" {
			samplePrefix = basePrefix + "/schema-samples"
		}
		schemaSink = events.NewS3Sink(writer, events.S3Config{Target: "s3", Prefix: samplePrefix, InstanceID: instanceID})
		slog.Info("unrecognized-shape sampling enabled",
			"prefix", samplePrefix,
			"samples_per_minute", envInt("OBSERVER_SCHEMA_SAMPLES_PER_MINUTE", 120))
	}

	// Refuse to ship pseudonymous identity to a durable network sink without a
	// salt: an unsalted key_hash is a reversible sha256(key). Defense-in-depth
	// alongside the Helm chart's install-time guard.
	keyHashSalt := loadKeyHashSalt()
	if bucket != "" && keyHashSalt == "" {
		fatal("a key-hash salt (OBSERVER_KEY_HASH_SALT or OBSERVER_KEY_HASH_SALT_SECRET_ID) is required when the S3 sink is enabled — without it key_hash is a reversible sha256(key); set a strong random salt")
	}

	procCfg := events.ProcessorConfig{BufferSize: bufferSize, Budget: budget, Limits: limitsFromEnv()}
	var spoolFull func() bool
	if writer != nil {
		spoolFull = writer.Full
		procCfg.Full = spoolFull
	}
	if schemaSink != nil {
		procCfg.SchemaSink = schemaSink
		procCfg.SchemaSamplesPerMinute = envInt("OBSERVER_SCHEMA_SAMPLES_PER_MINUTE", 120)
	}
	// The customer's Interceptor, when configured: every call's start, content
	// (when enabled) and record go to it; its verdicts are recorded as rows.
	var proc *events.Processor
	ic := setupInterceptor(instanceID, func(e events.Event) { proc.Offer(e) })
	// Who each credential belongs to (internal/identity): looked up at a new
	// credential's first request, learned from the provider's own account
	// responses, recorded as credential rows.
	idCfg := identityFromEnv()
	identityCtx, stopIdentity := context.WithCancel(context.Background())
	defer stopIdentity()
	ids, stopIDs := setupIdentity(identityCtx, idCfg, instanceID, func(e events.Event) { proc.Offer(e) })
	// Override mode (docs/OVERRIDE.md): the alias map and the org gate.
	gate, err := overrideFromEnv(ids, idCfg)
	if err != nil {
		fatal("override settings", "err", err)
	}
	procCfg.OnComplete = func(e *events.Event) {
		ids.Observe(e)
		if ic != nil && !e.Synthetic {
			rec, final := interceptor.Record(e, ids)
			ic.Complete(rec, final)
		}
	}
	proc = events.NewProcessor(sink, procCfg)
	stopStats := proc.StartStatsLogger(30 * time.Second)

	// Periodically flush the capture file so a live `tail -f` sees events
	// promptly and an ungraceful kill loses at most ~1s of capture, rather than
	// stranding everything in the write buffer until shutdown.
	stopFlush := func() {}
	if fileSink != nil {
		ticker := time.NewTicker(1 * time.Second)
		doneFlush := make(chan struct{})
		go func() {
			for {
				select {
				case <-doneFlush:
					return
				case <-ticker.C:
					if err := fileSink.Flush(); err != nil {
						slog.Error("periodic capture flush error", "err", err)
					}
				}
			}
		}()
		stopFlush = func() { ticker.Stop(); close(doneFlush) }
	}

	srv := extproc.New(extproc.Config{
		Processor:         proc,
		Budget:            budget,
		InstanceID:        instanceID,
		DevLogBodies:      devLogBodies,
		BodyPreviewCap:    bodyPreviewCap,
		CaptureFullBodies: captureFullBodies,
		KeyHashSalt:       keyHashSalt,
		KeyHintPrefix:     envInt("OBSERVER_KEY_HINT_PREFIX", 6),
		KeyHintSuffix:     envInt("OBSERVER_KEY_HINT_SUFFIX", 4),
		// Comma-separated request headers trusted to carry the client IP (e.g.
		// cf-connecting-ip behind an L7 proxy that sets it). Unset: use only the
		// connection's peer address, which a client cannot forge.
		ClientIPHeaders:     envList("OBSERVER_CLIENT_IP_HEADERS"),
		ProbeMarker:         probeMarker(keyHashSalt),
		Interceptor:         ic,
		Full:                spoolFull,
		Identities:          ids,
		IdentityWait:        idCfg.wait,
		EnforceIdentityWait: idCfg.enforceWait,
		Override:            gate,
		// How long enforce holds a request for its body (Envoy arms no message
		// timeout in FULL_DUPLEX_STREAMED); then onError decides.
		EnforceHoldTimeout: time.Duration(envInt("INTERCEPTOR_HOLD_TIMEOUT_SECONDS", int(extproc.DefaultEnforceHoldTimeout/time.Second))) * time.Second,
	})

	// Bound concurrent ext_proc streams (one per in-flight transaction). This
	// caps work, not memory: what streams hold is measured by the memory
	// budget.
	maxStreams := uint32(envInt("OBSERVER_MAX_CONCURRENT_STREAMS", 2048))
	grpcServer := grpc.NewServer(grpc.MaxConcurrentStreams(maxStreams))
	extprocv3.RegisterExternalProcessorServer(grpcServer, srv)

	// Envoy's access log (envoylog.go, docs/MCP.md envoy_log): its gRPC
	// access-log service, on this server, to the object store every
	// OBSERVER_ENVOY_LOG_SECONDS (0: counted, not written).
	elogCfg := envoyLogConfig{Pod: instanceID, Prefix: rawPrefix,
		Every: time.Duration(envInt("OBSERVER_ENVOY_LOG_SECONDS", 60)) * time.Second}
	if writer != nil && elogCfg.Every > 0 {
		elogCfg.Put = writer.NewObjectStream(events.ObjectStreamConfig{Target: rawTarget, ContentType: "application/gzip"}).Put
	}
	elog := newEnvoyLog(elogCfg)
	alsv3.RegisterAccessLogServiceServer(grpcServer, elog)
	stopELog := func() {}
	if elogCfg.Put != nil {
		stopELog = elog.start()
		slog.Info("envoy access log enabled", "key", envoyLogKey(rawPrefix, instanceID, time.Now()), "every_seconds", elogCfg.Every.Seconds())
	}

	healthSrv := health.NewServer()
	healthpb.RegisterHealthServer(grpcServer, healthSrv)
	healthSrv.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)

	lis, err := net.Listen("tcp", grpcAddr)
	if err != nil {
		fatal("grpc listen failed", "addr", grpcAddr, "err", err)
	}

	// HTTP side: liveness + stats, for probes and operators.
	mux := statsMux(proc, budget, ic, writer, ids, gate, srv, elog)
	mux.HandleFunc("/prestop", preStop(envDefault("OBSERVER_ENVOY_ADMIN", "127.0.0.1:9901"),
		time.Duration(envInt("OBSERVER_PRESTOP_TIMEOUT_SECONDS", 600))*time.Second))
	monitor, stopPathProbe := startPathProbe(mux, keyHashSalt)
	// The stats summary (summary.go, docs/MCP.md): /stats, the path probe and
	// this pod's Envoy counters, to the object store every interval.
	stopSummary := func() {}
	if every := envInt("OBSERVER_STATS_SUMMARY_SECONDS", 60); writer != nil && every > 0 {
		cfg := summaryConfig{
			Stats: statsSource{proc: proc, budget: budget, ic: ic, writer: writer, ids: ids, gate: gate, srv: srv, elog: elog}.doc,
			// Envoy's admin endpoint, inside this pod: read here, never exposed further.
			EnvoyAdmin: envDefault("OBSERVER_ENVOY_ADMIN", "127.0.0.1:9901"),
			Pod:        instanceID, Prefix: rawPrefix, Every: time.Duration(every) * time.Second,
			Put: writer.NewObjectStream(events.ObjectStreamConfig{Target: rawTarget, ContentType: "application/json"}).Put,
		}
		if monitor != nil {
			cfg.Probe = monitor.Results
		}
		stopSummary = startStatsSummary(cfg)
		slog.Info("stats summary enabled", "key", StatsKey(rawPrefix, instanceID, time.Now()), "every_seconds", every)
	}
	httpSrv := &http.Server{Addr: httpAddr, Handler: mux}
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("http server error", "err", err)
		}
	}()

	slog.Info("observer started",
		"instance", instanceID,
		"grpc_addr", grpcAddr,
		"http_addr", httpAddr,
		"buffer_size", bufferSize,
		"dev_log_bodies", devLogBodies)

	go func() {
		if err := grpcServer.Serve(lis); err != nil {
			fatal("grpc serve failed", "err", err)
		}
	}()

	// Graceful shutdown: stop accepting, drain buffer, flush sink.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	// Keep serving while Envoy learns this pod is going: it is gone from the headless
	// Service's DNS once terminating, and Envoy re-resolves every 5 s. Stopping at once
	// refused the ext_proc streams still routed here, and Envoy (failure_mode_allow)
	// passed those calls through unrecorded: "reported, not captured".
	if d := envInt("OBSERVER_SHUTDOWN_DELAY_SECONDS", 15); d > 0 {
		slog.Info("terminating: serving on while routing moves away", "seconds", d)
		time.Sleep(time.Duration(d) * time.Second)
	}
	slog.Info("shutting down, draining telemetry buffer")
	stopStats()
	stopFlush()
	stopPathProbe()
	// Envoy keeps its access-log streams open while it runs (in the chart it
	// has exited by now): end them, writing what they sent, so the graceful
	// stop below isn't held up.
	stopELog()
	elog.Close()
	grpcServer.GracefulStop()
	if ic != nil {
		ic.Close() // delivers queued callbacks (bounded by their timeout)
	}
	stopIDs()     // the lookups in flight end and their rows are offered; nothing is offered after this
	proc.Close()  // drains buffer and flushes sinks
	stopSummary() // a last summary, before the writer flushes
	if fileSink != nil {
		if err := fileSink.Close(); err != nil {
			slog.Error("capture file close error", "err", err)
		}
	}
	if writer != nil {
		// Seals what's buffered and waits until the spool is empty, so a graceful
		// shutdown uploads everything. Whatever can't be uploaded before the pod
		// is killed stays in the spool for the next observer on it.
		slog.Info("flushing the writer", "spool_files", writer.Stats().SpoolFiles)
		if err := writer.Close(); err != nil {
			slog.Error("writer close error", "err", err)
		}
	}
	_ = httpSrv.Close()
	s := proc.Stats()
	slog.Info("final stats",
		"accepted", s.Accepted,
		"emitted", s.Emitted,
		"last_resort_drops", s.LastResortDrops,
		"panics", s.Panics,
		"emit_errs", s.EmitErrs,
		"schema_sampled", s.SchemaSampled,
		"schema_cap_hit", s.SchemaCapHit,
		"schema_shape_repeat", s.SchemaShapeRepeat)
}

// fatal logs a structured error and exits non-zero. Used in place of
// log.Fatalf so startup failures are emitted as JSON like every other log line.
func fatal(msg string, args ...any) {
	slog.Error(msg, args...)
	os.Exit(1)
}

// logLevel parses an OBSERVER_LOG_LEVEL string into a slog.Level, defaulting to
// INFO for empty/unrecognized values.
func logLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// loadKeyHashSalt returns the key-hash salt: OBSERVER_KEY_HASH_SALT, or else
// the AWS Secrets Manager secret OBSERVER_KEY_HASH_SALT_SECRET_ID (name or
// ARN), read once at startup with the standard AWS credential chain (EKS Pod
// Identity or IRSA). Region comes from AWS_REGION, else OBSERVER_S3_REGION.
func loadKeyHashSalt() string {
	if v := os.Getenv("OBSERVER_KEY_HASH_SALT"); v != "" {
		return v
	}
	secretID := os.Getenv("OBSERVER_KEY_HASH_SALT_SECRET_ID")
	if secretID == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var opts []func(*config.LoadOptions) error
	if os.Getenv("AWS_REGION") == "" {
		opts = append(opts, config.WithRegion(os.Getenv("OBSERVER_S3_REGION")))
	}
	awsCfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		fatal("load AWS config for the key-hash salt", "err", err)
	}
	salt, err := fetchSalt(ctx, secretsmanager.NewFromConfig(awsCfg), secretID)
	if err != nil {
		fatal("read key-hash salt from Secrets Manager", "err", err)
	}
	slog.Info("key-hash salt loaded from Secrets Manager", "secret", secretID)
	return salt
}

// startPathProbe enables the interception-path health check when
// OBSERVER_PROBE_HOSTS is set: it probes each host through Envoy (see
// internal/probe) and serves the verdict at /healthz/path. It needs only the
// public interception CA chain. Returns a stop function.
func startPathProbe(mux *http.ServeMux, salt string) (*probe.Monitor, func()) {
	// OBSERVER_PROBE_TARGETS overrides what is requested per allowlist entry
	// ("entry=host/path"): a gentle path for bot-protected web hosts, a
	// concrete host for a wildcard entry (skipped without one). The entries in
	// OBSERVER_PROBE_TLS_ONLY (the hosts the catch-all serves) get the
	// handshake only, unless a target names them.
	targets := probe.ParseTargets(envList("OBSERVER_PROBE_HOSTS"), envList("OBSERVER_PROBE_TARGETS"), envList("OBSERVER_PROBE_TLS_ONLY"))
	if len(targets) == 0 {
		return nil, func() {}
	}
	rootsPath := envDefault("OBSERVER_PROBE_ROOTS", "/etc/aintercept/ca/ca-chain.crt")
	pemBytes, err := os.ReadFile(rootsPath)
	if err != nil {
		fatal("path probe: read roots", "path", rootsPath, "err", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pemBytes) {
		fatal("path probe: no certificates in roots file", "path", rootsPath)
	}
	m := &probe.Monitor{
		Prober: &probe.Prober{
			Target:          envDefault("OBSERVER_PROBE_TARGET", "envoy:443"),
			Roots:           roots,
			MinLeafValidity: envDuration("OBSERVER_PROBE_MIN_LEAF_VALIDITY", 30*time.Minute),
			Timeout:         envDuration("OBSERVER_PROBE_TIMEOUT", 10*time.Second),
			Marker:          probeMarker(salt),
		},
		Targets:  targets,
		Interval: envDuration("OBSERVER_PROBE_INTERVAL", 15*time.Second),
	}
	mux.Handle("/healthz/path", m)
	ctx, cancel := context.WithCancel(context.Background())
	go m.Run(ctx)
	slog.Info("path probe enabled", "target", m.Prober.Target, "targets", targets, "interval", m.Interval)
	return m, cancel
}

func statsMux(proc *events.Processor, budget *membudget.Budget, ic *interceptor.Client, writer *events.Writer, ids *identity.Cache, gate *override.Gate, srv *extproc.Server, elog *envoyLog) *http.ServeMux {
	src := statsSource{proc: proc, budget: budget, ic: ic, writer: writer, ids: ids, gate: gate, srv: srv, elog: elog}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	// Readiness never depends on the spool. A full spool fails closed only for
	// enforced calls, which are refused per stream; readiness gates the whole
	// pod, and observed traffic must keep flowing. Fullness is on /stats
	// (writer.full, LastResortDrops) for alerting.
	mux.HandleFunc("/healthz/ready", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/stats", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(src.doc())
	})
	return mux
}

// statsSource is what /stats serves, and what the stats summary writes to the
// object store (summary.go): each component's counters, only what's safe to
// show.
type statsSource struct {
	proc   *events.Processor
	budget *membudget.Budget
	ic     *interceptor.Client
	writer *events.Writer
	ids    *identity.Cache
	gate   *override.Gate
	srv    *extproc.Server
	elog   *envoyLog
}

func (s statsSource) doc() any {
	var ics *interceptor.Stats
	if s.ic != nil {
		st := s.ic.Stats()
		ics = &st
	}
	var ws *events.WriterStats
	if s.writer != nil {
		st := s.writer.Stats()
		ws = &st
	}
	var is *identity.Stats
	if s.ids != nil {
		st := s.ids.Stats()
		is = &st
	}
	var ovs *override.Stats
	if s.gate != nil {
		st := s.gate.Stats()
		ovs = &st
	}
	var held, conflicts uint64
	var ends map[string]uint64
	if s.srv != nil {
		held, conflicts, ends = s.srv.HoldExpired(), s.srv.CredentialConflicts(), s.srv.Ends()
	}
	var els *EnvoyLogStats
	if s.elog != nil {
		st := s.elog.Stats()
		els = &st
	}
	return struct {
		events.Stats
		Memory      budgetStats         `json:"memory"`
		Interceptor *interceptor.Stats  `json:"interceptor,omitempty"`
		Writer      *events.WriterStats `json:"writer,omitempty"`
		Identity    *identity.Stats     `json:"identity,omitempty"`
		Override    *override.Stats     `json:"override,omitempty"`
		// EnforceHoldExpired: enforced requests whose body hadn't arrived
		// by the hold deadline.
		EnforceHoldExpired uint64 `json:"enforce_hold_expired"`
		// CredentialConflicts: requests that carried more than one credential
		// (their rows' credential_conflict).
		CredentialConflicts uint64 `json:"credential_conflicts"`
		// CallEnds: HTTP calls ended, by how (events.End*): complete,
		// client_reset, upstream_reset, timeout (docs/PIPELINE.md §2.1).
		CallEnds map[string]uint64 `json:"call_ends,omitempty"`
		// EnvoyLog: Envoy's access-log lines received and written (envoylog.go).
		EnvoyLog *EnvoyLogStats `json:"envoy_log,omitempty"`
	}{s.proc.Stats(), statsOf(s.budget), ics, ws, is, ovs, held, conflicts, ends, els}
}

func defaultInstanceID() string {
	if h, err := os.Hostname(); err == nil && h != "" {
		return h
	}
	return "observer"
}

func envDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
		slog.Warn("invalid integer env var, using default", "key", key, "value", v, "default", def)
	}
	return def
}

// envList splits a comma-separated env var into trimmed, non-empty entries.
func envList(key string) []string {
	var out []string
	for _, v := range strings.Split(os.Getenv(key), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// probeMarker is the synthetic-traffic marker, or "" (tagging off) without a
// salt: an unsalted marker would be a public constant any client could send
// to have its traffic excluded as synthetic.
func probeMarker(salt string) string {
	if salt == "" {
		return ""
	}
	return probe.Marker(salt)
}

func envDuration(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
		slog.Warn("invalid duration env var, using default", "key", key, "value", v, "default", def)
	}
	return def
}

// preStop is the observer container's preStop hook (an httpGet), for the pod
// it shares with Envoy: it returns once Envoy has exited, so the observer keeps
// recording every stream Envoy still serves while it drains, and only then
// gets SIGTERM. Envoy is gone when its admin port refuses connections.
func preStop(envoyAdmin string, timeout time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			c, err := net.DialTimeout("tcp", envoyAdmin, time.Second)
			if err != nil {
				slog.Info("preStop: Envoy has exited; shutting down", "envoy_admin", envoyAdmin)
				w.WriteHeader(http.StatusOK)
				return
			}
			_ = c.Close()
			time.Sleep(time.Second)
		}
		slog.Warn("preStop: Envoy still up at the deadline; shutting down anyway", "envoy_admin", envoyAdmin)
		w.WriteHeader(http.StatusOK)
	}
}
