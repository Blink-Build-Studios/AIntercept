package extproc

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/capture"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/override"
)

// Override mode runs exactly the rules transparent interception does
// (docs/OVERRIDE.md). Two checks on the capture corpus:

// overrideOnly are the fields only an override call has.
func overrideOnly(k string) bool {
	k = turnPrefix.ReplaceAllString(k, "")
	for _, f := range []string{"alias", "org_check"} {
		if strings.HasSuffix(k, "."+f) {
			return true
		}
	}
	return false
}

// Every transparent case, replayed as the call stream of the same request
// sent to an alias, reads the same fields with the same values (the upstream
// as its host, the same identity lookup, the same Interceptor callbacks),
// plus the alias and the org check. This replays the real captures through
// the override path; it isn't a capture of override traffic (see
// TestCorpusOverrideTwins).
func TestCorpusThroughAnAlias(t *testing.T) {
	dirs, err := capture.Cases(corpusRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		c, err := capture.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if c.Request.Alias != "" {
			continue
		}
		t.Run(c.Name(corpusRoot), func(t *testing.T) {
			want := replayCase(t, c)
			via := *c
			via.Request.Alias, via.Request.OrgCheck = capture.OverrideAlias, override.CheckAllowed
			got := replayCase(t, &via)
			for _, k := range unionKeys(want, got) {
				if overrideOnly(k) {
					if g, ok := got[k]; !ok || (js(g) != `"`+capture.OverrideAlias+`"` && js(g) != `"`+override.CheckAllowed+`"`) {
						t.Errorf("%s: %v", k, got[k])
					}
					continue
				}
				if js(want[k]) != js(got[k]) {
					t.Errorf("%s: through an alias %s, transparent %s", k, js(got[k]), js(want[k]))
				}
			}
			for _, k := range []string{"row.alias", "row.org_check", "call.alias", "call.org_check"} {
				if _, ok := got[k]; !ok && want["row.host"] != nil {
					t.Errorf("through an alias, no %s", k)
				}
			}
		})
	}
}

// A captured override call (a case whose request has an alias, named
// <twin>-override) reads the same fields as its transparent twin, the same
// shape captured transparently, plus the alias and the org check. Values
// differ: they're two real calls.
func TestCorpusOverrideTwins(t *testing.T) {
	dirs, err := capture.Cases(corpusRoot)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, dir := range dirs {
		c, err := capture.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		if c.Request.Alias == "" {
			continue
		}
		n++
		name := c.Name(corpusRoot)
		t.Run(name, func(t *testing.T) {
			if !strings.HasSuffix(name, "-override") {
				t.Fatalf("an override case is named <its transparent twin>-override")
			}
			twinDir := strings.TrimSuffix(dir, "-override")
			want, err := readExpect(filepath.Join(twinDir, "expect.json"))
			if err != nil {
				t.Fatalf("its transparent twin: %v", err)
			}
			got, err := readExpect(filepath.Join(dir, "expect.json"))
			if err != nil {
				t.Fatal(err)
			}
			var wk, gk []string
			for k := range want {
				wk = append(wk, k)
			}
			for k := range got {
				if !overrideOnly(k) {
					gk = append(gk, k)
				}
			}
			slices.Sort(wk)
			slices.Sort(gk)
			if !slices.Equal(wk, gk) {
				t.Errorf("fields differ from %s's:\noverride    %v\ntransparent %v", filepath.Base(twinDir), gk, wk)
			}
		})
	}
	if n == 0 {
		t.Skip("no override capture yet (KNOWN_GAPS; docs/OVERRIDE.md, \"Verifying a client\")")
	}
}
