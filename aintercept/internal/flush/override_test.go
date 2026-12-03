package flush

import (
	"testing"
)

// Override mode (docs/OVERRIDE.md): a call that came through an alias is
// stored as its upstream's (calls.host), with the alias and the org check
// beside it; a transparent call has neither.
func TestOverrideColumns(t *testing.T) {
	db := fresh(t)
	o := end("o", "s", t0, t0+5)
	o.Call.Alias, o.Call.OrgCheck = "claude.example.com", "allowed"
	write(t, db, o, end("t", "s", t0, t0+6))
	for id, want := range map[string][3]string{
		"o": {"api.anthropic.com", "claude.example.com", "allowed"},
		"t": {"api.anthropic.com", "", ""},
	} {
		var host, alias, check string
		if err := db.QueryRow(ctx(t), `SELECT host, coalesce(alias, ''), coalesce(org_check, '') FROM calls WHERE call_id = $1`, id).
			Scan(&host, &alias, &check); err != nil {
			t.Fatal(err)
		}
		if got := [3]string{host, alias, check}; got != want {
			t.Errorf("%s: host, alias, org_check = %q, want %q", id, got, want)
		}
	}
}
