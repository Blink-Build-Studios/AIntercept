package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Images are the image refs in force (the chart's AINTERCEPT_IMAGE_* on the
// workers), recorded beside each configuration.
type Images struct {
	Aintercept string
	API        string
}

// configLock serializes the workers' config_history writes (a transaction
// lock: workers starting together write a change once).
const configLock = 0x636f6e666967 // "config"

// RecordConfig records the configuration view (the chart's config.json,
// docs/MCP.md) in config_history when its settings or the images differ from
// the newest row, and reports whether it wrote one. The settings are the view
// less revision and rendered_at, so a restart or a re-deploy of the same
// settings writes nothing. migration is the schema version the worker
// migrated to.
func RecordConfig(ctx context.Context, db *pgxpool.Pool, view []byte, img Images, migration int64) (bool, error) {
	var doc map[string]any
	if err := json.Unmarshal(view, &doc); err != nil || doc == nil {
		return false, fmt.Errorf("config view: not a JSON object: %v", err)
	}
	settings := make(map[string]any, len(doc))
	for k, v := range doc {
		if k != "revision" && k != "rendered_at" {
			settings[k] = v
		}
	}
	canonical, err := json.Marshal(settings) // map keys sorted: canonical
	if err != nil {
		return false, err
	}
	sum := sha256.Sum256(canonical)
	hash := hex.EncodeToString(sum[:])
	str := func(k string) any {
		if s, ok := doc[k].(string); ok {
			return s
		}
		return nil
	}
	var revision any
	if n, ok := doc["revision"].(float64); ok {
		revision = int64(n)
	}
	wrote := false
	err = pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(configLock)); err != nil {
			return err
		}
		var h, a, api string
		err := tx.QueryRow(ctx, `SELECT hash, coalesce(image_aintercept, ''), coalesce(image_api, '')
			FROM config_history ORDER BY id DESC LIMIT 1`).Scan(&h, &a, &api)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return err
		case h == hash && a == img.Aintercept && api == img.API:
			return nil
		}
		_, err = tx.Exec(ctx, `INSERT INTO config_history
			(hash, release, chart, revision, image_aintercept, image_api, migration_version, config)
			VALUES ($1, $2, $3, $4, nullif($5, ''), nullif($6, ''), $7, $8)`,
			hash, str("release"), str("chart"), revision, img.Aintercept, img.API, migration, view)
		wrote = err == nil
		return err
	})
	return wrote, err
}

// recordConfigFromEnv is RecordConfig at the worker's start: the view from the
// file AINTERCEPT_CONFIG_VIEW names (the chart's ConfigMap), the images from
// AINTERCEPT_IMAGE_AINTERCEPT and AINTERCEPT_IMAGE_API. With no view (a stack
// outside the chart) nothing is recorded.
func recordConfigFromEnv(ctx context.Context, db *pgxpool.Pool, getenv func(string) string, migration int64) error {
	path := getenv("AINTERCEPT_CONFIG_VIEW")
	if path == "" {
		slog.Info("worker: no configuration view (AINTERCEPT_CONFIG_VIEW unset): config_history not written")
		return nil
	}
	view, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		slog.Warn("worker: no configuration view at AINTERCEPT_CONFIG_VIEW: config_history not written", "path", path)
		return nil
	}
	if err != nil {
		return err
	}
	wrote, err := RecordConfig(ctx, db, view, Images{Aintercept: getenv("AINTERCEPT_IMAGE_AINTERCEPT"),
		API: getenv("AINTERCEPT_IMAGE_API")}, migration)
	if wrote {
		slog.Info("worker: recorded a configuration change in config_history")
	}
	return err
}
