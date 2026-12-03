package observer

import (
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/identity"
	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/override"
)

// overrideFromEnv builds override mode's org gate (docs/OVERRIDE.md) from
// OBSERVER_OVERRIDE_* (the chart's override block): OBSERVER_OVERRIDE_ALIASES
// ("alias=upstream,…"), the allowed organizations per provider
// (OBSERVER_OVERRIDE_ORGANIZATIONS_ANTHROPIC, _OPENAI, _CHATGPT) or
// OBSERVER_OVERRIDE_ALLOW_ANY_ORGANIZATION=true. No aliases: off (nil). The
// orgs it learns from responses are kept as long as the identity cache
// keeps an answer.
func overrideFromEnv(ids *identity.Cache, idCfg identityConfig) (*override.Gate, error) {
	aliases := map[string]string{}
	for _, kv := range envList("OBSERVER_OVERRIDE_ALIASES") {
		a, u, ok := strings.Cut(kv, "=")
		if a, u = strings.TrimSpace(a), strings.TrimSpace(u); !ok || a == "" || u == "" {
			return nil, fmt.Errorf("OBSERVER_OVERRIDE_ALIASES: %q isn't alias=upstream", kv)
		}
		aliases[a] = u
	}
	if len(aliases) == 0 {
		return nil, nil
	}
	orgs := map[string][]string{}
	for _, p := range []string{override.ProviderAnthropic, override.ProviderOpenAI, override.ProviderChatGPT} {
		if l := envList("OBSERVER_OVERRIDE_ORGANIZATIONS_" + strings.ToUpper(p)); len(l) > 0 {
			orgs[p] = l
		}
	}
	var owners override.Owners
	if ids != nil {
		owners = ids
	}
	g, err := override.New(override.Config{Aliases: aliases, Organizations: orgs,
		AllowAny:   os.Getenv("OBSERVER_OVERRIDE_ALLOW_ANY_ORGANIZATION") == "true",
		MaxEntries: idCfg.cache.MaxEntries, TTL: idCfg.cache.TTL}, owners)
	if err != nil {
		return nil, err
	}
	slog.Info("override mode", "aliases", aliases, "allow_any_organization", g.AllowAny(),
		"organizations", map[string]int{"anthropic": len(orgs["anthropic"]), "openai": len(orgs["openai"]), "chatgpt": len(orgs["chatgpt"])})
	return g, nil
}
