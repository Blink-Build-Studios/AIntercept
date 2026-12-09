package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/pg"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/process"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/records"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/refresh"
)

// Run is `aintercept worker`: v9's workers (docs/PIPELINE.md §2.2, §5). Every
// second each replica lists new raw files (when it holds the listing's lock
// and ListEvery has passed), loads unloaded files until none is left,
// refreshes dirty rollup rows until none is left to claim, and runs the
// housekeeping when it's due and the replica holds its lock.
// Configured by environment:
//
//	WORKER_POSTGRES_URL    the worker login's DSN (required)
//	WORKER_LOCAL_DIR       a local directory as the store (development), or
//	WORKER_S3_BUCKET, _REGION, _ENDPOINT, _PREFIX, _ACCESS_KEY_ID, _SECRET_ACCESS_KEY, _FORCE_PATH_STYLE
//	WORKER_LOADERS         files loaded at once (default 2)
//	WORKER_REFRESHERS      rollup rows refreshed at once (default 2)
//	WORKER_LIST_SECONDS    how often to list (default 5)
//	WORKER_RETENTION_DAYS  facts older than this are deleted (default 15; 0: never)
//	WORKER_RETENTION_CHATTER_DAYS  chatter calls (below) older than this are deleted
//	                       sooner, their counts kept (default 0: never; less than
//	                       WORKER_RETENTION_DAYS)
//	WORKER_RETENTION_CHATTER_KINDS  the channels that are chatter, comma separated
//	                       (default refresh.DefaultChatterKinds; never model)
//	WORKER_RAW_FILE_MB     the most a raw file's records may decode to, per file
//	                       loaded at once (default 128; records.RawFileBudget):
//	                       a file over it is refused, and quarantined after its
//	                       attempts
//	WORKER_SCHEMA_RESET    a database the migrations can't reach (from before
//	                       them, at another schema than v0.6.2's) is reset, and
//	                       every fact reloads from the raw files (default true;
//	                       false: the worker refuses to start)
//	WORKER_HTTP_LISTEN     /healthz, /lag and /metrics (default 0.0.0.0:9005)
//	AINTERCEPT_CONFIG_VIEW the chart's configuration view (config.json), recorded
//	                       in config_history at start when it changed, with
//	                       AINTERCEPT_IMAGE_AINTERCEPT and AINTERCEPT_IMAGE_API
func Run() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	fail := func(msg string, err error) {
		slog.Error("worker: "+msg, "err", err)
		os.Exit(1)
	}
	dsn := os.Getenv("WORKER_POSTGRES_URL")
	if dsn == "" {
		fail("WORKER_POSTGRES_URL is required (the worker login's DSN)", nil)
	}
	store, prefix, err := storeFromEnv(ctx)
	if err != nil {
		fail("store", err)
	}
	loaders, refreshers := envInt("WORKER_LOADERS", 2), envInt("WORKER_REFRESHERS", 2)
	records.RawFileBudget = envInt("WORKER_RAW_FILE_MB", records.RawFileBudget>>20) << 20
	db, err := pg.Open(ctx, dsn, int32(loaders+refreshers+2))
	if err != nil {
		fail("Postgres", err)
	}
	defer db.Close()
	addr := os.Getenv("WORKER_HTTP_LISTEN")
	if addr == "" {
		addr = "0.0.0.0:9005"
	}
	// Serving before migrating: a migration can take minutes on a big table,
	// and the liveness probe (/healthz) mustn't kill the pod meanwhile.
	srv := &http.Server{Addr: addr, Handler: Handler(db), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("worker: http", "err", err)
		}
	}()
	a, err := pg.Migrate(ctx, db, pg.Migrations, os.Getenv("WORKER_SCHEMA_RESET") != "false")
	switch {
	case err != nil:
		fail("schema", err) // a rollback (ErrNewer), or a database the migrations can't reach with the reset off
	case a.Reset:
		slog.Warn("worker: reset the database: every fact reloads from the raw files", "from", a.From, "version", a.To)
	case a.V062 || a.From != a.To:
		slog.Info("worker: migrated the database", "from", a.From, "v0.6.2", a.V062, "version", a.To, "reload", a.Reload)
	}
	// The configuration in force, when it changed (config_history, docs/MCP.md).
	// A failure here never stops the worker: the history misses a row, the data doesn't.
	if err := recordConfigFromEnv(ctx, db, os.Getenv, a.To); err != nil {
		slog.Warn("worker: config_history not written", "err", err)
	}
	days := 15
	if n, err := strconv.Atoi(os.Getenv("WORKER_RETENTION_DAYS")); err == nil && n >= 0 {
		days = n
	}
	chatterDays, chatterKinds, err := chatterFromEnv(days)
	if err != nil {
		fail("chatter retention", err)
	}
	slog.Info("worker: running", "loaders", loaders, "refreshers", refreshers, "retention_days", days,
		"chatter_days", chatterDays, "chatter_kinds", chatterKinds, "prefix", prefix)
	hk := &refresh.Housekeeper{SweepEvery: 30 * time.Second, RetainEvery: time.Hour, RetentionDays: days,
		ChatterDays: chatterDays, ChatterKinds: chatterKinds}
	Loop(ctx, db, store, prefix, loaders, refreshers, hk, time.Duration(envInt("WORKER_LIST_SECONDS", 5))*time.Second)
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(sctx)
}

// drain is refresh.Drain; tests stand in a slow one.
var drain = refresh.Drain

// Loop lists, loads, refreshes and keeps house until ctx ends. A failure
// (Postgres or the store down) is logged and retried on the next tick. hk nil:
// no housekeeping. The refreshers run on their own, beside listing and loading,
// so a slow refresh never holds up new data landing in Postgres.
func Loop(ctx context.Context, db *pgxpool.Pool, store process.Store, prefix string, loaders, refreshers int,
	hk *refresh.Housekeeper, listEvery time.Duration) {
	var refreshing sync.WaitGroup
	defer refreshing.Wait()
	for i := 0; i < refreshers; i++ {
		refreshing.Add(1)
		go func() {
			defer refreshing.Done()
			t := time.NewTicker(time.Second)
			defer t.Stop()
			for {
				if _, err := drain(ctx, db); err != nil && ctx.Err() == nil {
					slog.Warn("worker: refresh", "err", err)
				}
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		}()
	}
	var listed time.Time
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		if time.Since(listed) >= listEvery {
			if n, ok, err := List(ctx, db, store, prefix); err != nil && ctx.Err() == nil {
				slog.Warn("worker: list", "err", err)
			} else if ok {
				listed = time.Now()
				if n > 0 {
					slog.Debug("worker: listed", "new", n)
				}
			}
		}
		var wg sync.WaitGroup
		for i := 0; i < max(loaders, 1); i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for ctx.Err() == nil {
					key, err := Load(ctx, db, store)
					if err != nil && ctx.Err() == nil {
						slog.Warn("ALARM worker: load failed; tried again after a wait, up to its attempts", "key", key, "err", err)
					}
					if key == "" {
						return
					}
				}
			}()
		}
		wg.Wait()
		if hk != nil {
			if err := hk.Run(ctx, db); err != nil && ctx.Err() == nil {
				slog.Warn("worker: housekeeping", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Handler serves /healthz, /lag ({"oldest_unloaded_seconds": s}: the oldest
// unloaded file or dirty rollup row, quarantined files left out) and /metrics
// (the lag, how many raw files are quarantined, and how many calls this
// worker attributed away from the account they report: Mismatched). With Postgres
// unreachable /lag errors, and KEDA holds the count.
func Handler(db *pgxpool.Pool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(rw http.ResponseWriter, _ *http.Request) { _, _ = rw.Write([]byte("ok\n")) })
	mux.HandleFunc("/lag", func(rw http.ResponseWriter, r *http.Request) {
		lag, err := Lag(r.Context(), db)
		if err != nil {
			http.Error(rw, err.Error(), http.StatusServiceUnavailable)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(map[string]any{"oldest_unloaded_seconds": lag.Seconds()})
	})
	mux.HandleFunc("/metrics", func(rw http.ResponseWriter, r *http.Request) {
		lag, err := Lag(r.Context(), db)
		if err != nil {
			http.Error(rw, err.Error(), http.StatusServiceUnavailable)
			return
		}
		q, err := Quarantined(r.Context(), db)
		if err != nil {
			http.Error(rw, err.Error(), http.StatusServiceUnavailable)
			return
		}
		rw.Header().Set("Content-Type", "text/plain; version=0.0.4")
		fmt.Fprintf(rw, "# TYPE aintercept_ingest_lag_seconds gauge\naintercept_ingest_lag_seconds %g\n", lag.Seconds())
		fmt.Fprintf(rw, "# TYPE aintercept_ingest_quarantined_files gauge\naintercept_ingest_quarantined_files %d\n", q)
		fmt.Fprintf(rw, "# HELP aintercept_ingest_account_mismatch_total Calls attributed to their credential's verified owner, "+
			"not the account they report.\n# TYPE aintercept_ingest_account_mismatch_total counter\naintercept_ingest_account_mismatch_total %d\n",
			Mismatched())
	})
	return mux
}

// storeFromEnv is the store and prefix the WORKER_* environment names.
func storeFromEnv(ctx context.Context) (process.Store, string, error) {
	if dir := os.Getenv("WORKER_LOCAL_DIR"); dir != "" {
		return process.DirStore{Root: dir}, "", nil
	}
	if os.Getenv("WORKER_S3_BUCKET") == "" {
		return nil, "", errors.New("WORKER_LOCAL_DIR or WORKER_S3_BUCKET is required")
	}
	s, err := process.NewS3Store(ctx, process.S3Config{
		Bucket: os.Getenv("WORKER_S3_BUCKET"), Region: os.Getenv("WORKER_S3_REGION"), Endpoint: os.Getenv("WORKER_S3_ENDPOINT"),
		AccessKeyID: os.Getenv("WORKER_S3_ACCESS_KEY_ID"), SecretAccessKey: os.Getenv("WORKER_S3_SECRET_ACCESS_KEY"),
		ForcePathStyle: os.Getenv("WORKER_S3_FORCE_PATH_STYLE") == "true"})
	if err != nil {
		return nil, "", err
	}
	return s, os.Getenv("WORKER_S3_PREFIX"), nil
}

func envInt(key string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(key)); err == nil && n > 0 {
		return n
	}
	return def
}

// chatterFromEnv is chatter retention's days and channels
// (WORKER_RETENTION_CHATTER_DAYS, _KINDS) under retention of days (0: never).
func chatterFromEnv(days int) (int, []string, error) {
	n := 0
	if v := os.Getenv("WORKER_RETENTION_CHATTER_DAYS"); v != "" {
		var err error
		if n, err = strconv.Atoi(v); err != nil || n < 0 {
			return 0, nil, fmt.Errorf("WORKER_RETENTION_CHATTER_DAYS %q isn't a number of days", v)
		}
	}
	if n > 0 && days > 0 && n >= days {
		return 0, nil, fmt.Errorf("WORKER_RETENTION_CHATTER_DAYS (%d) must be less than WORKER_RETENTION_DAYS (%d)", n, days)
	}
	kinds := refresh.DefaultChatterKinds
	if v := os.Getenv("WORKER_RETENTION_CHATTER_KINDS"); v != "" {
		kinds = nil
		for _, k := range strings.Split(v, ",") {
			if k = strings.TrimSpace(k); k == "" {
				continue
			}
			if k == "model" {
				return 0, nil, errors.New("WORKER_RETENTION_CHATTER_KINDS can't name model: model calls are never chatter")
			}
			kinds = append(kinds, k)
		}
	}
	if n > 0 && len(kinds) == 0 {
		return 0, nil, errors.New("WORKER_RETENTION_CHATTER_KINDS names no channel")
	}
	return n, kinds, nil
}
