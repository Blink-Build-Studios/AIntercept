package observer

import (
	"testing"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/override"
)

// Override mode's settings (OBSERVER_OVERRIDE_*, from the chart's override
// block): none is off; aliases with organizations or allow-any build the
// gate; anything else is refused at startup.
func TestOverrideFromEnv(t *testing.T) {
	if g, err := overrideFromEnv(nil, identityConfig{}); g != nil || err != nil {
		t.Fatalf("no settings: %v, %v; want off", g, err)
	}
	t.Setenv("OBSERVER_OVERRIDE_ALIASES", "claude.example.com=api.anthropic.com, codex.example.com=chatgpt.com")
	if _, err := overrideFromEnv(nil, identityConfig{}); err == nil {
		t.Error("aliases with no organizations and no allow-any: no error")
	}
	t.Setenv("OBSERVER_OVERRIDE_ORGANIZATIONS_ANTHROPIC", "org-a,org-b")
	t.Setenv("OBSERVER_OVERRIDE_ORGANIZATIONS_CHATGPT", "ws-1")
	g, err := overrideFromEnv(nil, identityConfig{})
	if err != nil || g == nil {
		t.Fatalf("%v, %v", g, err)
	}
	if up, ok := g.Upstream("codex.example.com"); !ok || up != "chatgpt.com" {
		t.Errorf("codex alias: %q %v", up, ok)
	}
	if v := g.Decide("", "api.anthropic.com", nil); v.Check != override.CheckUnknown {
		t.Errorf("%+v", v)
	}
	t.Setenv("OBSERVER_OVERRIDE_ALIASES", "claude.example.com")
	if _, err := overrideFromEnv(nil, identityConfig{}); err == nil {
		t.Error("an alias without an upstream: no error")
	}
	t.Setenv("OBSERVER_OVERRIDE_ALIASES", "claude.example.com=api.anthropic.com")
	t.Setenv("OBSERVER_OVERRIDE_ORGANIZATIONS_ANTHROPIC", "")
	t.Setenv("OBSERVER_OVERRIDE_ORGANIZATIONS_CHATGPT", "")
	t.Setenv("OBSERVER_OVERRIDE_ALLOW_ANY_ORGANIZATION", "true")
	if g, err := overrideFromEnv(nil, identityConfig{}); err != nil || !g.AllowAny() {
		t.Errorf("allow any: %v, %v", g, err)
	}
}
