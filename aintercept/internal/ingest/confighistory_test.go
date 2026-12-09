package ingest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// config_history (docs/MCP.md, #148): each worker reads the configuration view
// at start and records it when its settings or the image refs differ from the
// newest row. One row per real change, never per restart.

const viewV1 = `{"release":"0.6.10","chart":"0.6.10","revision":3,"rendered_at":"2026-12-01T10:00:00Z",
	"recorded":{"interceptionMode":"content-free","retention":{"days":15}},"intercepted":{"allowlist":[{"host":"api.anthropic.com"}]}}`

var imgs = Images{Aintercept: "ghcr.io/example/aintercept:v0.6.10", API: "ghcr.io/example/aintercept-api:v0.6.10"}

type historyRow struct {
	hash, release, chart, imgA, imgAPI string
	revision                           int
	migration                          int64
	config                             map[string]any
}

func history(t *testing.T, db *pgxpool.Pool) []historyRow {
	t.Helper()
	rows, err := db.Query(ctx(t), `SELECT hash, release, chart, revision, image_aintercept, image_api, migration_version, config
		FROM config_history ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []historyRow
	for rows.Next() {
		var r historyRow
		var cfg []byte
		if err := rows.Scan(&r.hash, &r.release, &r.chart, &r.revision, &r.imgA, &r.imgAPI, &r.migration, &cfg); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(cfg, &r.config); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestConfigHistoryFirstStart(t *testing.T) {
	db := fresh(t)
	wrote, err := RecordConfig(ctx(t), db, []byte(viewV1), imgs, 12)
	if err != nil || !wrote {
		t.Fatalf("first start: wrote %v, %v", wrote, err)
	}
	h := history(t, db)
	if len(h) != 1 {
		t.Fatalf("%d rows", len(h))
	}
	r := h[0]
	if r.release != "0.6.10" || r.chart != "0.6.10" || r.revision != 3 || r.imgA != imgs.Aintercept || r.imgAPI != imgs.API ||
		r.migration != 12 || len(r.hash) != 64 {
		t.Errorf("row %+v", r)
	}
	if r.config["recorded"] == nil || r.config["rendered_at"] == nil {
		t.Errorf("config %v: want the view as rendered", r.config)
	}
}

// A restart, or a re-deploy of the same settings (a new revision and render
// time), writes nothing.
func TestConfigHistoryNoRowOnRestart(t *testing.T) {
	db := fresh(t)
	if _, err := RecordConfig(ctx(t), db, []byte(viewV1), imgs, 12); err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	_ = json.Unmarshal([]byte(viewV1), &v)
	v["revision"], v["rendered_at"] = 4, "2026-12-02T10:00:00Z"
	redeploy, _ := json.Marshal(v)
	for _, view := range [][]byte{[]byte(viewV1), redeploy} {
		if wrote, err := RecordConfig(ctx(t), db, view, imgs, 12); err != nil || wrote {
			t.Errorf("restart: wrote %v, %v", wrote, err)
		}
	}
	if n := len(history(t, db)); n != 1 {
		t.Errorf("%d rows, want 1", n)
	}
}

// A changed setting or a changed image ref is a row each.
func TestConfigHistoryRowOnChange(t *testing.T) {
	db := fresh(t)
	if _, err := RecordConfig(ctx(t), db, []byte(viewV1), imgs, 12); err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	_ = json.Unmarshal([]byte(viewV1), &v)
	v["recorded"].(map[string]any)["retention"] = map[string]any{"days": 30}
	changed, _ := json.Marshal(v)
	if wrote, err := RecordConfig(ctx(t), db, changed, imgs, 12); err != nil || !wrote {
		t.Fatalf("changed setting: wrote %v, %v", wrote, err)
	}
	newImage := imgs
	newImage.API = "ghcr.io/example/aintercept-api:v0.6.11"
	if wrote, err := RecordConfig(ctx(t), db, changed, newImage, 12); err != nil || !wrote {
		t.Fatalf("changed image: wrote %v, %v", wrote, err)
	}
	h := history(t, db)
	if len(h) != 3 || h[0].hash == h[1].hash || h[1].hash != h[2].hash || h[2].imgAPI != newImage.API {
		t.Errorf("rows %+v", h)
	}
	// Back to the first settings: a row again (the newest row is what's compared).
	if wrote, err := RecordConfig(ctx(t), db, []byte(viewV1), newImage, 12); err != nil || !wrote {
		t.Errorf("reverted: wrote %v, %v", wrote, err)
	}
}

// Workers starting together write the change once.
func TestConfigHistoryConcurrentStarts(t *testing.T) {
	db := fresh(t)
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := RecordConfig(ctx(t), db, []byte(viewV1), imgs, 12); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := len(history(t, db)); n != 1 {
		t.Errorf("%d rows, want 1", n)
	}
}

func TestConfigHistoryRefusesABadView(t *testing.T) {
	db := fresh(t)
	for _, bad := range []string{"", "not json", "[1,2]"} {
		if _, err := RecordConfig(ctx(t), db, []byte(bad), imgs, 12); err == nil {
			t.Errorf("%q recorded", bad)
		}
	}
}

// At start: the file AINTERCEPT_CONFIG_VIEW names, the images from
// AINTERCEPT_IMAGE_*. No file (a stack outside the chart): nothing recorded,
// and the worker runs on.
func TestConfigHistoryFromEnv(t *testing.T) {
	db := fresh(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(viewV1), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"AINTERCEPT_CONFIG_VIEW": filepath.Join(dir, "config.json"),
		"AINTERCEPT_IMAGE_AINTERCEPT": imgs.Aintercept, "AINTERCEPT_IMAGE_API": imgs.API}
	if err := recordConfigFromEnv(ctx(t), db, func(k string) string { return env[k] }, 12); err != nil {
		t.Fatal(err)
	}
	if h := history(t, db); len(h) != 1 || h[0].imgA != imgs.Aintercept {
		t.Errorf("rows %+v", h)
	}
	for _, path := range []string{"", filepath.Join(dir, "missing.json")} {
		if err := recordConfigFromEnv(ctx(t), db, func(k string) string {
			if k == "AINTERCEPT_CONFIG_VIEW" {
				return path
			}
			return ""
		}, 12); err != nil {
			t.Errorf("%q: %v", path, err)
		}
	}
	if n := len(history(t, db)); n != 1 {
		t.Errorf("%d rows", n)
	}
}
