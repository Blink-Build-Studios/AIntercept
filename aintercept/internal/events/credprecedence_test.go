package events

import (
	"slices"
	"strings"
	"testing"
)

// A request's credential is the one its provider authenticates with, when it
// carries more than one (issue #150): Anthropic takes x-api-key before a
// bearer token, OpenAI and ChatGPT the bearer, Gemini its key header, then
// the query's. A blank, repeated or no-break-space value is never taken, and
// never hides a set one: whenever CredentialConflict sees a credential, the
// key hash names one.
func TestCredentialPrecedence(t *testing.T) {
	const nbsp = " "
	hosts := map[string]string{
		"anthropic": "api.anthropic.com",
		"claude.ai": "claude.ai",
		"openai":    "api.openai.com",
		"chatgpt":   "chatgpt.com",
		"gemini":    "generativelanguage.googleapis.com",
		"other":     "api.deepseek.com",
	}
	for _, c := range []struct {
		name  string
		pairs [][2]string
		// want is the credential taken, by provider ("*": every provider).
		want     map[string]string
		multiple bool
	}{
		{"a bearer", [][2]string{{"authorization", "Bearer B"}}, map[string]string{"*": "B"}, false},
		{"an x-api-key", [][2]string{{"x-api-key", "X"}}, map[string]string{"*": "X"}, false},
		{"bearer and x-api-key", [][2]string{{"Authorization", "Bearer B"}, {"x-api-key", "X"}},
			map[string]string{"anthropic": "X", "claude.ai": "X", "openai": "B", "chatgpt": "B", "gemini": "B", "other": "B"}, true},
		{"x-api-key and bearer, the other order", [][2]string{{"x-api-key", "X"}, {"authorization", "Bearer B"}},
			map[string]string{"anthropic": "X", "claude.ai": "X", "openai": "B", "chatgpt": "B", "gemini": "B", "other": "B"}, true},
		{"a blank bearer beside x-api-key", [][2]string{{"authorization", "Bearer "}, {"x-api-key", "X"}}, map[string]string{"*": "X"}, false},
		{"a no-break-space bearer beside x-api-key", [][2]string{{"authorization", "Bearer " + nbsp}, {"x-api-key", "X"}}, map[string]string{"*": "X"}, false},
		{"an empty authorization beside x-api-key", [][2]string{{"authorization", ""}, {"x-api-key", "X"}}, map[string]string{"*": "X"}, false},
		{"x-api-key, then a blank one", [][2]string{{"x-api-key", "X"}, {"x-api-key", " "}}, map[string]string{"*": "X"}, false},
		{"a blank x-api-key, then one", [][2]string{{"x-api-key", nbsp}, {"x-api-key", "X"}}, map[string]string{"*": "X"}, false},
		{"x-api-key twice, differently", [][2]string{{"x-api-key", "X"}, {"x-api-key", "Y"}}, map[string]string{"*": "X"}, true},
		{"the same x-api-key twice", [][2]string{{"x-api-key", "X"}, {"X-Api-Key", " X "}}, map[string]string{"*": "X"}, false},
		{"bearer twice, differently", [][2]string{{"authorization", "Bearer B"}, {"authorization", "Bearer C"}}, map[string]string{"*": "B"}, true},
		{"a goog key and a bearer", [][2]string{{"authorization", "Bearer B"}, {"x-goog-api-key", "G"}},
			map[string]string{"anthropic": "B", "claude.ai": "B", "openai": "B", "chatgpt": "B", "gemini": "G", "other": "B"}, true},
		{"a query key and a bearer", [][2]string{{":path", "/v1/models?key=Q"}, {"authorization", "Bearer B"}},
			map[string]string{"anthropic": "B", "claude.ai": "B", "openai": "B", "chatgpt": "B", "gemini": "Q", "other": "B"}, true},
		{"a goog key and a query key", [][2]string{{":path", "/v1/models?key=Q"}, {"x-goog-api-key", "G"}}, map[string]string{"*": "G"}, true},
		{"a blank goog key beside a query key", [][2]string{{":path", "/v1/models?key=Q"}, {"x-goog-api-key", nbsp}}, map[string]string{"*": "Q"}, false},
		{"a blank query key beside a bearer", [][2]string{{":path", "/v1/models?key=%20"}, {"authorization", "Bearer B"}}, map[string]string{"*": "B"}, false},
		{"api-key and x-api-key", [][2]string{{"api-key", "A"}, {"x-api-key", "X"}}, map[string]string{"*": "X"}, true},
		{"a session cookie", [][2]string{{"cookie", "a=1"}, {"cookie", "sessionKey=S"}}, map[string]string{"*": "S"}, false},
		{"a session cookie beside a bearer", [][2]string{{"cookie", "sessionKey=S"}, {"authorization", "Bearer B"}}, map[string]string{"*": "B"}, true},
		{"a blank bearer beside a session cookie", [][2]string{{"cookie", "sessionKey=S"}, {"authorization", "Bearer " + nbsp}}, map[string]string{"*": "S"}, false},
		{"a split session cookie", [][2]string{{"cookie", "__Secure-next-auth.session-token.0=ab; __Secure-next-auth.session-token.1=cd"}}, map[string]string{"*": "abcd"}, false},
		{"only blanks", [][2]string{{"authorization", "Bearer " + nbsp}, {"x-api-key", " "}, {"cookie", "theme=dark"}}, map[string]string{"*": ""}, false},
	} {
		for p, host := range hosts {
			want, ok := c.want[p]
			if !ok {
				want = c.want["*"]
			}
			creds := readCredentials(c.pairs)
			if got := creds.pick(host); got != want {
				t.Errorf("%s, %s: took %q, want %q", c.name, p, got, want)
			}
			if got := CredentialConflict(c.pairs) != ""; got != c.multiple {
				t.Errorf("%s: conflict %v, want %v", c.name, got, c.multiple)
			}
			if len(creds) > 0 && creds.pick(host) == "" {
				t.Errorf("%s, %s: CredentialConflict sees a credential, but none is taken", c.name, p)
			}
			// A header map (one value per name) of the same request takes the
			// same one, at the host its :authority names.
			if !repeats(c.pairs) {
				m := map[string]string{":authority": host}
				for _, kv := range c.pairs {
					m[kv[0]] = kv[1]
				}
				if got := APIKey(m); got != want {
					t.Errorf("%s, %s: APIKey %q, want %q", c.name, p, got, want)
				}
				if got := APIKeyAt(host, m); got != want {
					t.Errorf("%s, %s: APIKeyAt %q, want %q", c.name, p, got, want)
				}
				if h := HashAPIKey(m, "s"); (h == "") != (want == "") || want != "" && h != HashAPIKey(map[string]string{"x-api-key": want}, "s") {
					t.Errorf("%s, %s: key hash %q isn't %q's", c.name, p, h, want)
				}
			}
		}
	}
}

// repeats reports whether pairs name a header twice (any case): a map can't
// hold that request.
func repeats(pairs [][2]string) bool {
	var seen []string
	for _, kv := range pairs {
		n := strings.ToLower(kv[0])
		if slices.Contains(seen, n) {
			return true
		}
		seen = append(seen, n)
	}
	return false
}
