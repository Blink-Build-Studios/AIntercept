package flush

import "testing"

// A call's Envoy id and its trail (records/trail.go) are on its calls row: the
// start's while it's open, the end's once it ends (migration 0013).
func TestEnvoyIDAndTrailAreStored(t *testing.T) {
	db := fresh(t)
	s := start("a", "s", t0)
	s.Call.EnvoyID, s.Call.Trail = "0b7f2c4e-9a51-4d8e-b3c6-2f1e8d9a7c55", "H@0 B1/10!@1"
	open := start("open", "s", t0)
	open.Call.EnvoyID, open.Call.Trail = "1c8a3d5f-0b62-4e9f-a4d7-3a2f9e0b8d66", "H!@0"
	write(t, db, s, open)
	e := end("a", "s", t0, t0+5)
	e.Call.EnvoyID, e.Call.Trail = s.Call.EnvoyID, "H@0 B1/10!@1 h200@800 b3/900!@801-900 C@901"
	write(t, db, e)
	for id, want := range map[string][2]string{"a": {e.Call.EnvoyID, e.Call.Trail}, "open": {open.Call.EnvoyID, open.Call.Trail}} {
		var envoyID, trail *string
		if err := db.QueryRow(ctx(t), "SELECT envoy_id, trail FROM calls WHERE call_id = $1", id).Scan(&envoyID, &trail); err != nil {
			t.Fatal(err)
		}
		if envoyID == nil || *envoyID != want[0] || trail == nil || *trail != want[1] {
			t.Errorf("call %s: envoy_id %v trail %v, want %q %q", id, envoyID, trail, want[0], want[1])
		}
	}
}
