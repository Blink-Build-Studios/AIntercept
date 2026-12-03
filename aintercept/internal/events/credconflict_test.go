package events

import "testing"

// A request whose credential is ambiguous: more than one credential source,
// or one repeated with different values. The provider may authenticate with
// a different one than the key hash names (override mode refuses these).
func TestCredentialConflict(t *testing.T) {
	for _, c := range []struct {
		name  string
		pairs [][2]string
		want  bool
	}{
		{"none", [][2]string{{":path", "/v1/messages"}}, false},
		{"one bearer", [][2]string{{"authorization", "Bearer a"}}, false},
		{"one x-api-key", [][2]string{{"x-api-key", "a"}}, false},
		{"the same x-api-key twice", [][2]string{{"x-api-key", "a"}, {"X-Api-Key", "a"}}, false},
		{"bearer and x-api-key", [][2]string{{"Authorization", "Bearer g"}, {"x-api-key", "a"}}, true},
		{"x-api-key twice, differently", [][2]string{{"x-api-key", "a"}, {"x-api-key", "b"}}, true},
		{"x-api-key twice, the other order", [][2]string{{"x-api-key", "b"}, {"x-api-key", "a"}}, true},
		{"bearer twice, differently", [][2]string{{"authorization", "Bearer a"}, {"authorization", "Bearer b"}}, true},
		{"api-key and x-goog-api-key", [][2]string{{"api-key", "a"}, {"x-goog-api-key", "b"}}, true},
		{"a query key and a header", [][2]string{{":path", "/v1/models?key=a"}, {"x-goog-api-key", "a"}}, true},
		{"two query keys", [][2]string{{":path", "/v1/models?key=a&key=b"}}, true},
		{"a session cookie and a bearer", [][2]string{{"cookie", "sessionKey=s; other=1"}, {"authorization", "Bearer a"}}, true},
		{"split cookies, one session", [][2]string{{"cookie", "a=1"}, {"cookie", "sessionKey=s"}}, false},
		{"two session cookies, differently", [][2]string{{"cookie", "sessionKey=s"}, {"cookie", "sessionKey=t"}}, true},
		{"an unrelated cookie and a key", [][2]string{{"cookie", "theme=dark"}, {"x-api-key", "a"}}, false},
		{"an empty header beside a key", [][2]string{{"authorization", ""}, {"x-api-key", "a"}}, false},
	} {
		if got := CredentialConflict(c.pairs) != ""; got != c.want {
			t.Errorf("%s: conflict %v, want %v", c.name, got, c.want)
		}
	}
}
