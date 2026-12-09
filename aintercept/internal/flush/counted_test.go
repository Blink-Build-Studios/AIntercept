package flush

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/canon"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/records"
)

// plugins is a call to a counted endpoint (the catalog's chatgpt.plugin_directory):
// its start, or with endAt its end.
func plugins(id, keyHash string, at, endAt int64, status int64, bytes int64) records.Record {
	c := &canon.Request{CallID: id, CorrelationID: id, StartNS: at, KeyHash: keyHash, Product: canon.ProductCodex,
		Host: "chatgpt.com", Method: "GET", Path: "/backend-api/ps/plugins/list?scope=GLOBAL&limit=200&pageToken=x"}
	kind := records.KindCallStart
	if endAt != 0 {
		kind = records.KindCallEnd
		c.EndNS, c.Status, c.ResponseBytes, c.RequestBytes = endAt, status, bytes, 10
	}
	return records.Record{Kind: kind, CallID: id, Call: c}
}

// A counted endpoint's calls get no calls row and no rollup marks: each call
// counts once, at its end, by endpoint, credential and UTC day.
func TestCollapseCountsCountedEndpoints(t *testing.T) {
	day2 := t0 + 24*60*minute
	rows := Collapse([]records.Record{
		plugins("a", "kh1", t0, 0, 0, 0),
		plugins("a", "kh1", t0, t0+1, 200, 1000), // a's end: a counts once
		plugins("b", "kh1", t0, t0+2, 200, 2000),
		plugins("c", "kh1", t0, t0+3, 503, 0),     // an error
		plugins("d", "kh2", t0, t0+4, 200, 500),   // another credential
		plugins("e", "kh1", day2, day2+1, 200, 7), // another day
		plugins("f", "kh1", t0, 0, 0, 0),          // no end yet: not counted
		end("m", "s1", t0, t0+5),                  // an ordinary call is unaffected
	})
	if len(rows.Calls) != 1 || rows.Calls[0].R.CallID != "m" {
		t.Fatalf("only the ordinary call gets a calls row, got %+v", rows.Calls)
	}
	if only := Collapse([]records.Record{end("m", "s1", t0, t0+5)}); !reflect.DeepEqual(rows.Dirty, only.Dirty) {
		t.Fatalf("counted calls mark no rollup: got %v, want the ordinary call's %v", rows.Dirty, only.Dirty)
	}
	want := []Counted{
		{Endpoint: "chatgpt.plugin_directory", KeyHash: "kh1", Calls: 3, Errors: 1, RequestBytes: 30, ResponseBytes: 3000, First: t0 + 1, Last: t0 + 3},
		{Endpoint: "chatgpt.plugin_directory", KeyHash: "kh2", Calls: 1, Errors: 0, RequestBytes: 10, ResponseBytes: 500, First: t0 + 4, Last: t0 + 4},
		{Endpoint: "chatgpt.plugin_directory", KeyHash: "kh1", Calls: 1, Errors: 0, RequestBytes: 10, ResponseBytes: 7, First: day2 + 1, Last: day2 + 1},
	}
	if len(rows.Counted) != len(want) {
		t.Fatalf("counted rows: got %+v", rows.Counted)
	}
	for i, w := range want {
		g := rows.Counted[i]
		w.Day = g.Day
		if g != w {
			t.Errorf("row %d: got %+v, want %+v", i, g, w)
		}
	}
	if d0, d1 := rows.Counted[0].Day, rows.Counted[2].Day; d0.Hour() != 0 || d0.Location().String() != "UTC" || d1.Sub(d0).Hours() != 24 {
		t.Errorf("days are UTC midnights a day apart: %v, %v", d0, d1)
	}
}

// A probe's call to a counted endpoint isn't counted.
func TestCollapseSkipsSyntheticCountedCalls(t *testing.T) {
	r := plugins("p", "kh1", t0, t0+1, 200, 1)
	r.Call.Synthetic = true
	if rows := Collapse([]records.Record{r}); len(rows.Counted) != 0 || len(rows.Calls) != 0 {
		t.Fatalf("a probe is neither counted nor a row: %+v", rows)
	}
}

// The counted_calls rows: one raw file's totals, set (not added), so loading
// a file again writes the same row and two files add up by summing.
func TestCountedCallsAreIdempotentPerFile(t *testing.T) {
	db := fresh(t)
	load := func(key string, rs ...records.Record) {
		t.Helper()
		if err := pgx.BeginFunc(ctx(t), db, func(tx pgx.Tx) error { _, err := WriteTx(ctx(t), tx, "pod-1", rs, key, nil); return err }); err != nil {
			t.Fatal(err)
		}
	}
	file1 := []records.Record{plugins("a", "kh1", t0, t0+1, 200, 1000), plugins("b", "kh1", t0, t0+2, 404, 2000)}
	load("raw/1", file1...)
	load("raw/1", file1...) // the same file again: same totals
	load("raw/2", plugins("c", "kh1", t0, t0+3, 200, 4000))
	var rows, calls, errs, bytes int64
	if err := db.QueryRow(ctx(t), `SELECT count(*), sum(calls), sum(errors), sum(response_bytes) FROM counted_calls
		WHERE key_hash = 'kh1' AND endpoint = 'chatgpt.plugin_directory'`).Scan(&rows, &calls, &errs, &bytes); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || calls != 3 || errs != 1 || bytes != 7000 {
		t.Fatalf("got %d rows, %d calls, %d errors, %d bytes; want 2, 3, 1, 7000", rows, calls, errs, bytes)
	}
	if n := count(t, db, "calls"); n != 0 {
		t.Fatalf("counted calls write no calls rows, got %d", n)
	}
	var key string
	if err := db.QueryRow(ctx(t), `SELECT raw_key FROM counted_calls ORDER BY raw_key LIMIT 1`).Scan(&key); err != nil || key != "raw/1" {
		t.Fatalf("rows carry their file: %q %v", key, err)
	}
}
