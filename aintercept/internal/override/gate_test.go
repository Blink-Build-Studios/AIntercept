package override

import (
	"testing"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/identity"
)

// owners is a fake identity cache: the credentials whose owners a lookup
// confirmed.
type owners map[string]identity.Owner

func (o owners) Get(keyHash string) (identity.Known, bool) {
	ow, ok := o[keyHash]
	return identity.Known{Owner: ow, How: "lookup"}, ok
}

const (
	allowedOrg = "org-allowed"
	foreignOrg = "org-foreign"
	otherOrg   = "org-other-allowed"
)

func gate(t *testing.T, o owners) *Gate {
	t.Helper()
	g, err := New(Config{
		Aliases: map[string]string{
			"claude.example.com": "api.anthropic.com",
			"openai.example.com": "api.openai.com",
			"codex.example.com":  "chatgpt.com",
			"gemini.example.com": "generativelanguage.googleapis.com",
		},
		Organizations: map[string][]string{
			ProviderAnthropic: {allowedOrg},
			ProviderOpenAI:    {allowedOrg, otherOrg},
			ProviderChatGPT:   {allowedOrg},
		},
	}, o)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestUpstream(t *testing.T) {
	g := gate(t, nil)
	for alias, want := range map[string]string{
		"claude.example.com":      "api.anthropic.com",
		"Claude.Example.com":      "api.anthropic.com",
		"claude.example.com:8080": "api.anthropic.com",
		"other.example.com":       "",
		"api.anthropic.com":       "",
	} {
		if got, _ := g.Upstream(alias); got != want {
			t.Errorf("Upstream(%q) = %q, want %q", alias, got, want)
		}
	}
}

// Each provider's decisions: the org a call is checked against is the one it
// names, else the credential's own; it's refused when that org is outside the
// list, allowed only when it's also one the provider confirmed for the
// credential, and unknown otherwise.
func TestDecide(t *testing.T) {
	o := owners{
		// Anthropic: the lookup names the credential's one org.
		"ant-allowed": {OrgID: allowedOrg},
		"ant-foreign": {OrgID: foreignOrg},
		// ChatGPT: the accounts the resolver's response lists.
		"gpt-member":  {AccountID: allowedOrg, Memberships: allowedOrg + " " + foreignOrg},
		"gpt-foreign": {AccountID: foreignOrg, Memberships: foreignOrg},
		// OpenAI: the orgs /v1/me lists (Memberships), its default (OrgID).
		"oai-member":  {AccountID: "user-1", OrgID: allowedOrg, Memberships: allowedOrg + " " + otherOrg},
		"oai-foreign": {AccountID: "user-2", OrgID: foreignOrg, Memberships: foreignOrg},
		"oai-mixed":   {AccountID: "user-3", OrgID: foreignOrg, Memberships: allowedOrg + " " + foreignOrg},
	}
	g := gate(t, o)
	for _, c := range []struct {
		name, key, host string
		hdrs            map[string]string
		want            string
		org             string
	}{
		{"anthropic, the credential's org allowed", "ant-allowed", "api.anthropic.com", nil, CheckAllowed, allowedOrg},
		{"anthropic, a foreign org", "ant-foreign", "api.anthropic.com", nil, CheckDenied, foreignOrg},
		{"anthropic, not yet known", "ant-new", "api.anthropic.com", nil, CheckUnknown, ""},
		{"anthropic ignores the org a client reports", "ant-foreign", "api.anthropic.com",
			map[string]string{"x-organization-uuid": allowedOrg, "anthropic-organization-id": allowedOrg}, CheckDenied, foreignOrg},
		{"anthropic, no credential", "", "api.anthropic.com", nil, CheckUnknown, ""},

		{"chatgpt, a member of the allowed workspace it names", "gpt-member", "chatgpt.com",
			map[string]string{"chatgpt-account-id": allowedOrg}, CheckAllowed, allowedOrg},
		{"chatgpt, naming a foreign workspace", "gpt-member", "chatgpt.com",
			map[string]string{"chatgpt-account-id": foreignOrg}, CheckDenied, foreignOrg},
		{"chatgpt, naming an allowed workspace it isn't a member of", "gpt-foreign", "chatgpt.com",
			map[string]string{"chatgpt-account-id": allowedOrg}, CheckDenied, allowedOrg},
		{"chatgpt, naming an allowed workspace, memberships unknown", "gpt-new", "chatgpt.com",
			map[string]string{"chatgpt-account-id": allowedOrg}, CheckUnknown, allowedOrg},
		{"chatgpt, naming none: the credential's own", "gpt-member", "chatgpt.com", nil, CheckAllowed, allowedOrg},
		{"chatgpt, naming none, a foreign credential", "gpt-foreign", "chatgpt.com", nil, CheckDenied, foreignOrg},

		{"openai, naming a foreign org", "oai-new", "api.openai.com",
			map[string]string{"OpenAI-Organization": foreignOrg}, CheckDenied, foreignOrg},
		{"openai, naming an allowed org, memberships unknown", "oai-new", "api.openai.com",
			map[string]string{"openai-organization": allowedOrg}, CheckUnknown, allowedOrg},
		{"openai, naming none, unknown", "oai-new", "api.openai.com", nil, CheckUnknown, ""},
		{"openai, naming none: the credential's default org", "oai-member", "api.openai.com", nil, CheckAllowed, allowedOrg},
		{"openai, naming another org it's a member of", "oai-member", "api.openai.com",
			map[string]string{"OpenAI-Organization": otherOrg}, CheckAllowed, otherOrg},
		{"openai, naming a foreign org it's a member of", "oai-mixed", "api.openai.com",
			map[string]string{"OpenAI-Organization": foreignOrg}, CheckDenied, foreignOrg},
		{"openai, naming none: a foreign default", "oai-mixed", "api.openai.com", nil, CheckDenied, foreignOrg},
		{"openai, naming an allowed org it isn't a member of", "oai-foreign", "api.openai.com",
			map[string]string{"OpenAI-Organization": allowedOrg}, CheckDenied, allowedOrg},

		{"gemini names no org", "gem", "generativelanguage.googleapis.com", nil, CheckUnknown, ""},
		{"a catch-all host names no org", "x", "new.example.com", nil, CheckUnknown, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := g.Decide(c.key, c.host, c.hdrs)
			if v.Check != c.want || v.Org != c.org {
				t.Errorf("Decide = %+v, want %s (org %q)", v, c.want, c.org)
			}
			if (v.Check == CheckDenied) != v.Refuse() {
				t.Errorf("Refuse() = %v for %s", v.Refuse(), v.Check)
			}
		})
	}
}

// A provider's org header is server data: learned per credential, it gates
// the credential's later calls.
func TestLearnedOrgGatesLaterCalls(t *testing.T) {
	g := gate(t, owners{})
	if v := g.Decide("k1", "api.anthropic.com", nil); v.Check != CheckUnknown {
		t.Fatalf("first call: %+v, want unknown", v)
	}
	g.Learn("k1", "api.anthropic.com", nil, foreignOrg, 200)
	if v := g.Decide("k1", "api.anthropic.com", nil); v.Check != CheckDenied || v.Org != foreignOrg {
		t.Errorf("after a foreign org's response: %+v, want denied", v)
	}
	g.Learn("k2", "api.anthropic.com", nil, allowedOrg, 200)
	if v := g.Decide("k2", "api.anthropic.com", nil); v.Check != CheckAllowed {
		t.Errorf("after an allowed org's response: %+v, want allowed", v)
	}

	// OpenAI's response header (openai-organization) names the org, not its
	// ID: it teaches the gate nothing, so a key's calls aren't refused for an
	// org "name" that's never in the list (a real response: a lowercase slug).
	g.Learn("o1", "api.openai.com", nil, "example-co-name", 200)
	if v := g.Decide("o1", "api.openai.com", nil); v.Check != CheckUnknown {
		t.Errorf("openai after a response naming its org: %+v, want unknown", v)
	}
	g2 := gate(t, owners{"o2": {AccountID: "user-1", OrgID: allowedOrg, Memberships: allowedOrg}})
	g2.Learn("o2", "api.openai.com", nil, "example-co-name", 200)
	if v := g2.Decide("o2", "api.openai.com", nil); v.Check != CheckAllowed || v.Org != allowedOrg {
		t.Errorf("openai member after a response naming its org: %+v, want allowed", v)
	}
}

// Naming an allowed org never turns an unknown or a foreign credential into
// "allowed": only the provider's own answers can.
func TestClientHeadersNeverAllow(t *testing.T) {
	g := gate(t, owners{"ant-foreign": {OrgID: foreignOrg}, "gpt-foreign": {AccountID: foreignOrg, Memberships: foreignOrg},
		"oai-foreign": {AccountID: "user-2", OrgID: foreignOrg, Memberships: foreignOrg}})
	named := map[string]string{
		"openai-organization": allowedOrg, "chatgpt-account-id": allowedOrg,
		"anthropic-organization-id": allowedOrg, "x-organization-uuid": allowedOrg,
		"x-aintercept-org-check": CheckAllowed, "x-aintercept-org": allowedOrg,
	}
	for _, host := range []string{"api.anthropic.com", "api.openai.com", "chatgpt.com"} {
		for _, key := range []string{"", "unknown-key", "ant-foreign", "gpt-foreign", "oai-foreign"} {
			if v := g.Decide(key, host, named); v.Check == CheckAllowed {
				t.Errorf("%s, credential %q naming allowed orgs: %+v", host, key, v)
			}
		}
	}
}

// With allowAnyOrganization every call is allowed and recorded unchecked.
func TestAllowAny(t *testing.T) {
	g, err := New(Config{Aliases: map[string]string{"a.example.com": "api.anthropic.com"}, AllowAny: true}, owners{"k": {OrgID: foreignOrg}})
	if err != nil {
		t.Fatal(err)
	}
	if v := g.Decide("k", "api.anthropic.com", nil); v.Check != CheckUnchecked || v.Refuse() {
		t.Errorf("Decide = %+v, want unchecked", v)
	}
}

func TestConfigErrors(t *testing.T) {
	for name, c := range map[string]Config{
		"no orgs and not allow-any":  {Aliases: map[string]string{"a.example.com": "api.anthropic.com"}},
		"orgs and allow-any":         {Aliases: map[string]string{"a.example.com": "api.anthropic.com"}, AllowAny: true, Organizations: map[string][]string{ProviderAnthropic: {"o"}}},
		"an unknown provider":        {Aliases: map[string]string{"a.example.com": "api.anthropic.com"}, Organizations: map[string][]string{"gemini": {"o"}}},
		"an alias that's a provider": {Aliases: map[string]string{"api.openai.com": "api.anthropic.com"}, AllowAny: true},
	} {
		if _, err := New(c, nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// Learned orgs expire with the identity cache's TTL, and the cache is bounded.
func TestLearnedBounded(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	g, err := New(Config{Aliases: map[string]string{"a.example.com": "api.anthropic.com"},
		Organizations: map[string][]string{ProviderAnthropic: {allowedOrg}},
		MaxEntries:    2, TTL: time.Hour, Now: func() time.Time { return now }}, nil)
	if err != nil {
		t.Fatal(err)
	}
	g.Learn("a", "api.anthropic.com", nil, allowedOrg, 200)
	g.Learn("b", "api.anthropic.com", nil, allowedOrg, 200)
	g.Learn("c", "api.anthropic.com", nil, allowedOrg, 200)
	if v := g.Decide("a", "api.anthropic.com", nil); v.Check != CheckUnknown {
		t.Errorf("the least recently used credential past MaxEntries: %+v, want unknown", v)
	}
	if v := g.Decide("c", "api.anthropic.com", nil); v.Check != CheckAllowed {
		t.Errorf("c: %+v", v)
	}
	now = now.Add(2 * time.Hour)
	if v := g.Decide("c", "api.anthropic.com", nil); v.Check != CheckUnknown {
		t.Errorf("past the TTL: %+v, want unknown", v)
	}
}

// Mismatches are counted, with every decision, on Stats.
func TestStats(t *testing.T) {
	g := gate(t, owners{"ant-foreign": {OrgID: foreignOrg}})
	g.Decide("ant-foreign", "api.anthropic.com", nil)
	g.Decide("x", "api.anthropic.com", nil)
	g.Mismatch()
	s := g.Stats()
	if s.Checks[CheckDenied] != 1 || s.Checks[CheckUnknown] != 1 || s.Mismatches != 1 {
		t.Errorf("stats %+v", s)
	}
}

// Only a successful response is the provider vouching for the credential: an
// error response's org header confirms nothing.
func TestLearnOnlyFromSuccess(t *testing.T) {
	g := gate(t, owners{})
	for _, status := range []int{401, 403, 429, 500} {
		g.Learn("k", "api.anthropic.com", nil, allowedOrg, status)
		if v := g.Decide("k", "api.anthropic.com", nil); v.Check != CheckUnknown {
			t.Errorf("after a %d naming the allowed org: %+v, want unknown", status, v)
		}
	}
	g.Learn("k", "api.anthropic.com", nil, allowedOrg, 200)
	if v := g.Decide("k", "api.anthropic.com", nil); v.Check != CheckAllowed {
		t.Errorf("after a 200: %+v", v)
	}
}
