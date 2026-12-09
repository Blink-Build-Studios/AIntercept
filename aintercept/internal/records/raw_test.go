package records

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/canon"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/events"
)

// v9's raw files (docs/PIPELINE.md §2.1): the sink writes every record and,
// for each completed call, its rows, as gzip members back to back; each
// completed call's member is readable alone by its byte range.

type memberLog struct {
	mu  sync.Mutex
	buf []byte
	n   int
}

func (m *memberLog) Write(b []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.buf = append(m.buf, b...)
	m.n++
	return nil
}

func rawSink(t *testing.T, raw *memberLog) *Sink {
	return NewSink(SinkConfig{Incarnation: "pod-a-1-ab", MaxAge: time.Hour, Raw: raw, Now: func() time.Time { return t1 }})
}

func TestRawFileHoldsEveryRecordTheSinkWrites(t *testing.T) {
	raw := &memberLog{}
	s := rawSink(t, raw)
	// What the sink's assembler makes of the same rows.
	a := NewAssembler("pod-a-1-ab")
	var want []Record
	for _, e := range sampleRows() {
		l, _ := json.Marshal(e.WithoutContent())
		want = append(want, a.Apply(&e, l, "")...)
	}
	want = append(want, a.Flush()...)
	for _, e := range sampleRows() {
		if err := s.Emit(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	got, _, err := ReadRawFile(raw.buf)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || !reflect.DeepEqual(ids(got), ids(want)) {
		t.Fatalf("the raw file's records %v, the sink's %v", ids(got), ids(want))
	}
	// The whole file is one gzip stream to any reader.
	zr, err := gzip.NewReader(bytes.NewReader(raw.buf))
	if err != nil {
		t.Fatal(err)
	}
	all, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(all), "\n"); n < len(got) {
		t.Fatalf("whole-file read: %d lines for %d records", n, len(got))
	}
}

func TestRawMembersAreReadableByRange(t *testing.T) {
	raw := &memberLog{}
	s := rawSink(t, raw)
	rows := sampleRows()
	for _, e := range rows {
		if err := s.Emit(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Flush(); err != nil {
		t.Fatal(err)
	}
	_, ranges, err := ReadRawFile(raw.buf)
	if err != nil {
		t.Fatal(err)
	}
	byCall := map[string]RawRange{}
	for _, r := range ranges {
		byCall[r.CallID] = r
	}
	// c1 (complete), c2 (a disconnect), w1 (its connection) and a1 (an analytics batch) completed.
	for _, id := range []string{"c1", "c2", "w1", "a1"} {
		r, ok := byCall[id]
		if !ok {
			t.Fatalf("no range for %s: %v", id, ranges)
		}
		zr, err := gzip.NewReader(bytes.NewReader(raw.buf[r.Offset : r.Offset+r.Len]))
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		zr.Multistream(false)
		var rowsSeen, ends int
		sc := bufio.NewScanner(zr)
		for sc.Scan() {
			l := sc.Bytes()
			if IsRawRecordLine(l) {
				var rl struct{ Record Record }
				if err := json.Unmarshal(l, &rl); err != nil {
					t.Fatal(err)
				}
				if rl.Record.CallID == id && (rl.Record.Kind == KindCallEnd || rl.Record.Kind == KindWSConnection) {
					ends++
				}
				continue
			}
			var e events.Event
			if err := json.Unmarshal(l, &e); err != nil || e.CorrelationID != id {
				t.Fatalf("%s's member has a row of %q (%v)", id, e.CorrelationID, err)
			}
			rowsSeen++
		}
		if rowsSeen == 0 || ends == 0 {
			t.Fatalf("%s's member: %d rows, %d end records", id, rowsSeen, ends)
		}
	}
	if _, ok := byCall["w1#1"]; ok {
		t.Fatal("a WebSocket turn has no member of its own")
	}
}

func TestRawKeyLayout(t *testing.T) {
	start := time.Date(2026, 11, 14, 9, 0, 0, 5, time.UTC)
	got := events.ResolveUploadKey(RawKey("pre/", "pod-a")(3, start), time.Date(2026, 11, 14, 10, 2, 0, 0, time.UTC))
	if want := "pre/raw/2026-11-14/10/pod-a/1794646800000000005-000003.ndjson.gz"; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	if got := RawPrefix(""); got != "raw/" {
		t.Fatalf("RawPrefix: %s", got)
	}
	if pod, ok := RawPod("pre/raw/2026-11-14/10/pod-a/1-1.ndjson.gz"); !ok || pod != "pod-a" {
		t.Fatalf("RawPod: %q %v", pod, ok)
	}
}

func ids(rs []Record) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.RecordID + "/" + r.RoutingKey
	}
	sort.Strings(out)
	return out
}

// CanonDirRaw (canon -raw: a capture converted to raw files) holds exactly the
// records CanonDirRecords (canon -load) hands over, each pod in its own stream.
func TestCanonDirRawMatchesCanonDirRecords(t *testing.T) {
	rows := sampleRows()
	dir := t.TempDir()
	writeRaw(t, dir, rows, 4)
	var want []Record
	if _, err := CanonDirRecords(context.Background(), dir, func(rs []Record) error {
		want = append(want, rs...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	streams := map[string]*memberLog{}
	st, err := CanonDirRaw(context.Background(), dir, func(pod string) RawWriter {
		if streams[pod] == nil {
			streams[pod] = &memberLog{}
		}
		return streams[pod]
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []Record
	ranged := 0
	for _, m := range streams {
		rs, ranges, err := ReadRawFile(m.buf)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, rs...)
		ranged += len(ranges)
	}
	if st.Records != int64(len(want)) || len(streams) == 0 || ranged == 0 {
		t.Fatalf("records %d, want %d; %d streams, %d ranges", st.Records, len(want), len(streams), ranged)
	}
	a, b := canonicalSet(want), canonicalSet(got)
	if strings.Join(a, "\n") != strings.Join(b, "\n") {
		t.Fatalf("records differ:\nCanonDirRecords\n%s\nCanonDirRaw\n%s", strings.Join(a, "\n"), strings.Join(b, "\n"))
	}
}

// A credential record in a raw file written before outcomes (handoff §11U)
// still reads: its account and source, every newer field empty (the flush
// takes it as a person's: flush.TestCredentialFromBeforeOutcomesIsAPerson).
func TestRawCredentialRecordFromBeforeOutcomesReads(t *testing.T) {
	old := `{"record":{"Version":1,"RecordID":"i-00000000000000000001","Kind":"credential","Instance":"pod-1","RoutingKey":"a:acct-9",` +
		`"Bucket":3,"Credential":{"KeyHash":"kh-9","KeyHint":"sk-ant…0009","AccountID":"acct-9","Source":"lookup","NS":1794477600000000000}}}`
	rs, _, err := ReadRawFile(rawMember([][]byte{[]byte(old)}))
	if err != nil {
		t.Fatal(err)
	}
	want := Credential{KeyHash: "kh-9", KeyHint: "sk-ant…0009", AccountID: "acct-9", Source: "lookup", NS: 1794477600000000000}
	if len(rs) != 1 || rs[0].Credential == nil || *rs[0].Credential != want {
		t.Errorf("records %+v, want one with %+v", rs, want)
	}
}

// recordLine is r as a raw file's record line, uncleaned (as an older observer,
// or one without the caps, wrote it).
func recordLine(t *testing.T, r Record) []byte {
	t.Helper()
	l, err := json.Marshal(rawRecord{Record: &r})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// A worker cleans each record it reads (docs/PIPELINE.md §3.1): a raw file
// written without the caps loads the same values one written with them would.
func TestReadRawFileCleansRecords(t *testing.T) {
	long := strings.Repeat("v", 5000)
	tools := make([]string, 3000)
	for i := range tools {
		tools[i] = fmt.Sprintf("%05d_%s", i, strings.Repeat("t", 300))
	}
	c := &canon.Request{CallID: "c1", CorrelationID: "c1", SessionID: "s1", PersonID: long, PreviousMessageID: long,
		UserAgent: "ua\x00" + long, ToolsOffered: canon.Marshal(tools)}
	rs, _, err := ReadRawFile(rawMember([][]byte{recordLine(t, Record{Kind: KindCallEnd, CallID: "c1", Call: c})}))
	if err != nil || len(rs) != 1 {
		t.Fatalf("%d records, %v", len(rs), err)
	}
	checkClean(t, rs)
	got := rs[0].Call
	if got.PersonID != canon.CapText(long) || got.PreviousMessageID != canon.CapText(long) || got.SessionID != "s1" ||
		got.ToolsOffered != canon.CleanToolList(c.ToolsOffered) {
		t.Errorf("account %d bytes, previous message %d bytes, tool list %d bytes", len(got.PersonID), len(got.PreviousMessageID), len(got.ToolsOffered))
	}
}

// One record too big to hold (over MaxRawRecordBytes) is passed over, not
// read: the file's other records load, and a row line of any size (a body in
// full mode) is never held either (item 2 of #155: memory per file is bounded).
func TestReadRawFileSkipsARecordTooBigToHold(t *testing.T) {
	huge := recordLine(t, Record{Kind: KindCallEnd, CallID: "huge", Call: &canon.Request{CallID: "huge",
		ToolsOffered: strings.Repeat("x", MaxRawRecordBytes)}})
	row := []byte(`{"phase":"complete","body":"` + strings.Repeat("b", 2*MaxRawRecordBytes) + `"}`)
	ok := func(id string) []byte {
		return recordLine(t, Record{Kind: KindCallEnd, CallID: id, Call: &canon.Request{CallID: id, CorrelationID: id}})
	}
	file := append(rawMember([][]byte{ok("a"), huge, ok("b"), row}), rawMember([][]byte{ok("c")})...)
	rs, ranges, err := ReadRawFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rs {
		ids = append(ids, r.CallID)
	}
	if strings.Join(ids, ",") != "a,b,c" {
		t.Errorf("records %v, want a, b and c", ids)
	}
	if len(ranges) != 2 || ranges[0].CallID != "a" || ranges[1].CallID != "b" || ranges[0].Offset != 0 {
		t.Errorf("ranges %+v: want a's and b's, the first member's", ranges)
	}
}

// A file whose records come to more than RawFileBudget is refused whole
// (ErrRawFileTooBig): the worker's memory stays bounded however a file
// decompresses, and the file is quarantined after its attempts (ingest).
func TestReadRawFileRefusesAFileOverItsBudget(t *testing.T) {
	defer func(b int) { RawFileBudget = b }(RawFileBudget)
	RawFileBudget = 1 << 20
	var lines [][]byte
	for i := 0; i < 200; i++ {
		lines = append(lines, recordLine(t, Record{Kind: KindCallEnd, CallID: fmt.Sprint(i),
			Call: &canon.Request{CallID: fmt.Sprint(i), UserAgent: strings.Repeat("u", 500), DetailJSON: `"` + strings.Repeat("d", 8000) + `"`}}))
	}
	if _, _, err := ReadRawFile(rawMember(lines)); !errors.Is(err, ErrRawFileTooBig) {
		t.Fatalf("err %v, want ErrRawFileTooBig", err)
	}
	if rs, _, err := ReadRawFile(rawMember(lines[:50])); err != nil || len(rs) != 50 {
		t.Fatalf("under the budget: %d records, %v", len(rs), err)
	}
}
