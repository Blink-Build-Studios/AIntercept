package chart

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The API is stateless (docs/PIPELINE.md §6): it reads Postgres and a call's raw
// member itself, so it has no fixed replica count (an HPA on CPU scales it), no
// mirror sidecar and no volume but the read-only RDS CA bundle and the
// configuration view (configview.yaml).
func TestStatelessAPI(t *testing.T) {
	docs := render(t, "api.enabled=true")
	dep := find(docs, "Deployment", "api")
	if dep == nil {
		t.Fatal("no api Deployment")
	}
	if r := get(dep, "spec", "replicas"); r != nil {
		t.Errorf("replicas %v: the HPA owns the count", r)
	}
	cs := byName(get(dep, "spec", "template", "spec", "containers"))
	if len(cs) != 1 || cs["api"] == nil {
		t.Errorf("containers %v: want the api alone (no mirror sidecar)", cs)
	}
	vols := byName(get(dep, "spec", "template", "spec", "volumes"))
	delete(vols, "postgres-ca")
	delete(vols, "config-view")
	if len(vols) != 0 {
		t.Errorf("volumes %v: the API keeps nothing", vols)
	}
	env := byName(get(cs["api"], "env"))
	for name, want := range map[string]string{"AINTERCEPT_S3_BUCKET": "b", "AINTERCEPT_S3_REGION": "r"} {
		if env[name] == nil || env[name]["value"] != want {
			t.Errorf("env %s = %v, want %q", name, env[name], want)
		}
	}
	for _, gone := range []string{"AINTERCEPT_RAW_URL", "AINTERCEPT_SHAPED_DIR", "AINTERCEPT_DB_DIR", "AINTERCEPT_STORE",
		"AINTERCEPT_CACHE_DIR", "AINTERCEPT_CACHE_BYTES", "AINTERCEPT_MEMORY_LIMIT", "AINTERCEPT_CONTAINER_MEMORY", "AINTERCEPT_THREADS"} {
		if env[gone] != nil {
			t.Errorf("env %s is still set", gone)
		}
	}
	hpa := find(docs, "HorizontalPodAutoscaler", "api")
	if hpa == nil {
		t.Fatal("no HPA for the api")
	}
	if get(hpa, "spec", "scaleTargetRef", "name") != "api" || get(hpa, "spec", "metrics", "0", "resource", "name") != "cpu" {
		t.Errorf("HPA %v: want CPU on the api Deployment", hpa["spec"])
	}
}

// An upgrade's schema change never restarts the API: it's unready (503 on
// /api/v1/status) until the workers have applied its schema, and its liveness
// probe never reads the database.
func TestAPIProbes(t *testing.T) {
	c := byName(get(find(render(t, "api.enabled=true"), "Deployment", "api"), "spec", "template", "spec", "containers"))["api"]
	if p := get(c, "readinessProbe", "httpGet", "path"); p != "/api/v1/status" {
		t.Errorf("readiness probe %v, want /api/v1/status", p)
	}
	if p := get(c, "livenessProbe", "httpGet", "path"); p != "/healthz" {
		t.Errorf("liveness probe %v, want /healthz", p)
	}
}

// The API names the providers whose admin directory the observers have
// (handoff §11U: /attribution's directories, the DirectoryNotice): the same
// setting, observer.identityDirectory, never the admin key itself.
func TestAPIKnowsTheDirectories(t *testing.T) {
	env := func(set ...string) map[string]map[string]any {
		c := byName(get(find(render(t, append([]string{"api.enabled=true"}, set...)...), "Deployment", "api"),
			"spec", "template", "spec", "containers"))["api"]
		return byName(get(c, "env"))
	}
	if d := env()["AINTERCEPT_DIRECTORIES"]; d == nil || d["value"] != "" {
		t.Errorf("no directory: AINTERCEPT_DIRECTORIES %v, want empty", d)
	}
	e := env("observer.identityDirectory.anthropic.adminKeySecret=admin")
	if d := e["AINTERCEPT_DIRECTORIES"]; d == nil || d["value"] != "anthropic" {
		t.Errorf("Anthropic's directory: AINTERCEPT_DIRECTORIES %v, want anthropic", d)
	}
	if e["OBSERVER_IDENTITY_ANTHROPIC_ADMIN_KEY"] != nil {
		t.Error("the API was given the admin key")
	}
}

// The MCP server (docs/MCP.md) is off by default, and on only behind the
// identity check: it reads every row and raw file, so not even
// allowUnauthenticated lets it serve without api.auth.
func TestAPIMCP(t *testing.T) {
	base := []string{"api.enabled=true", "api.auth.jwtHeader=Cf-Access-Jwt-Assertion",
		"api.auth.jwksUrl=https://team.example.com/certs", "api.auth.audience=ui-aud"}
	env := func(set ...string) map[string]map[string]any {
		c := byName(get(find(render(t, set...), "Deployment", "api"), "spec", "template", "spec", "containers"))["api"]
		return byName(get(c, "env"))
	}
	if e := env(base...); e["AINTERCEPT_MCP_ENABLED"] != nil {
		t.Errorf("MCP is on by default: %v", e["AINTERCEPT_MCP_ENABLED"])
	}
	if e := env(append(base, "api.mcp.enabled=true")...); e["AINTERCEPT_MCP_ENABLED"] == nil || e["AINTERCEPT_MCP_ENABLED"]["value"] != "true" {
		t.Errorf("api.mcp.enabled: AINTERCEPT_MCP_ENABLED %v", e["AINTERCEPT_MCP_ENABLED"])
	}
	for _, set := range [][]string{
		{"api.enabled=true", "api.mcp.enabled=true"},
		{"api.enabled=true", "api.mcp.enabled=true", "api.auth.allowUnauthenticated=true"},
	} {
		if out := renderFails(t, set...); !strings.Contains(out, "api.mcp.enabled serves every row") {
			t.Errorf("%v: want the MCP guard, got %s", set, out)
		}
	}
}

// api.auth.audience is one audience or a list, passed comma-separated (with
// /mcp's own proxy app, its audience goes in api.mcp.audience instead:
// TestAPIMCPAudience).
func TestAPIAudiences(t *testing.T) {
	aud := func(set ...string) any {
		c := byName(get(find(render(t, append([]string{"api.enabled=true", "api.auth.jwtHeader=h",
			"api.auth.jwksUrl=https://team.example.com/certs"}, set...)...), "Deployment", "api"), "spec", "template", "spec", "containers"))["api"]
		return byName(get(c, "env"))["AINTERCEPT_AUTH_AUDIENCE"]["value"]
	}
	if got := aud("api.auth.audience=ui-aud"); got != "ui-aud" {
		t.Errorf("one audience: %v", got)
	}
	if got := aud("api.auth.audience={ui-aud,mcp-aud}"); got != "ui-aud,mcp-aud" {
		t.Errorf("two audiences: %v, want ui-aud,mcp-aud", got)
	}
}

// /mcp's own audience (#139, docs/MCP.md): api.mcp.audience, one value or a
// list, reaches the API as AINTERCEPT_MCP_AUDIENCE; it needs api.auth (the same
// proxy, JWKS, header and issuer), and shares nothing with api.auth.audience.
// Unset, the API gets no AINTERCEPT_MCP_AUDIENCE: every route takes api.auth's.
func TestAPIMCPAudience(t *testing.T) {
	base := []string{"api.enabled=true", "api.mcp.enabled=true", "api.auth.jwtHeader=h",
		"api.auth.jwksUrl=https://team.example.com/certs", "api.auth.audience=ui-aud"}
	env := func(set ...string) map[string]map[string]any {
		c := byName(get(find(render(t, append(base, set...)...), "Deployment", "api"), "spec", "template", "spec", "containers"))["api"]
		return byName(get(c, "env"))
	}
	if e := env()["AINTERCEPT_MCP_AUDIENCE"]; e != nil {
		t.Errorf("unset: AINTERCEPT_MCP_AUDIENCE %v, want none", e)
	}
	if got := env("api.mcp.audience=mcp-aud")["AINTERCEPT_MCP_AUDIENCE"]; got == nil || got["value"] != "mcp-aud" {
		t.Errorf("one audience: %v", got)
	}
	if got := env("api.mcp.audience={mcp-a,mcp-b}")["AINTERCEPT_MCP_AUDIENCE"]; got == nil || got["value"] != "mcp-a,mcp-b" {
		t.Errorf("a list: %v, want mcp-a,mcp-b", got)
	}
	if got := env("api.mcp.audience=mcp-aud")["AINTERCEPT_AUTH_AUDIENCE"]; got == nil || got["value"] != "ui-aud" {
		t.Errorf("api.auth.audience: %v, want the UI's alone", got)
	}
	for _, c := range []struct {
		set  []string
		want string
	}{
		{[]string{"api.enabled=true", "api.mcp.audience=mcp-aud"}, "api.mcp.audience is checked by the identity check: it needs api.auth"},
		{append(base, "api.mcp.audience=ui-aud"), `share "ui-aud"`},
		{append(base, "api.mcp.audience={mcp-aud,ui-aud}"), `share "ui-aud"`},
	} {
		if out := renderFails(t, c.set...); !strings.Contains(out, c.want) {
			t.Errorf("%v: want %q, got %s", c.set, c.want, out)
		}
	}
}

// The MCP audit trail (#142) is on whenever MCP is: its env, and its spool (an
// emptyDir, the API's only writable volume). Off needs acknowledgeNoAudit;
// failClosed is opt-in. The sql cap (#141) reaches the API as
// AINTERCEPT_MCP_SQL_CONCURRENCY.
func TestAPIMCPAudit(t *testing.T) {
	base := []string{"api.enabled=true", "api.mcp.enabled=true", "api.auth.jwtHeader=h",
		"api.auth.jwksUrl=https://team.example.com/certs", "api.auth.audience=ui-aud"}
	pod := func(set ...string) (map[string]map[string]any, map[string]map[string]any, map[string]map[string]any) {
		spec := get(find(render(t, append(base, set...)...), "Deployment", "api"), "spec", "template", "spec")
		c := byName(get(spec, "containers"))["api"]
		return byName(get(c, "env")), byName(get(spec, "volumes")), byName(get(c, "volumeMounts"))
	}
	val := func(e map[string]map[string]any, name string) any {
		if e[name] == nil {
			return nil
		}
		return e[name]["value"]
	}
	e, vols, mounts := pod()
	for name, want := range map[string]any{
		"AINTERCEPT_MCP_AUDIT_ENABLED":              "true",
		"AINTERCEPT_MCP_AUDIT_FAIL_CLOSED":          "false",
		"AINTERCEPT_MCP_AUDIT_SPOOL":                "/var/spool/aintercept/mcp-audit",
		"AINTERCEPT_MCP_SQL_CONCURRENCY":            "4",
		"AINTERCEPT_MCP_AUDIT_ACKNOWLEDGE_NO_AUDIT": nil,
	} {
		if got := val(e, name); got != want {
			t.Errorf("default: %s = %v, want %v", name, got, want)
		}
	}
	if v := vols["mcp-audit-spool"]; v == nil || get(v, "emptyDir", "sizeLimit") != "256Mi" {
		t.Errorf("the spool volume: %v", v)
	}
	if m := mounts["mcp-audit-spool"]; m == nil || m["mountPath"] != "/var/spool/aintercept/mcp-audit" {
		t.Errorf("the spool mount: %v", m)
	}
	e, _, _ = pod("api.mcp.audit.failClosed=true", "api.mcp.sqlConcurrency=2")
	if val(e, "AINTERCEPT_MCP_AUDIT_FAIL_CLOSED") != "true" || val(e, "AINTERCEPT_MCP_SQL_CONCURRENCY") != "2" {
		t.Errorf("failClosed, sqlConcurrency: %v %v", e["AINTERCEPT_MCP_AUDIT_FAIL_CLOSED"], e["AINTERCEPT_MCP_SQL_CONCURRENCY"])
	}
	e, vols, _ = pod("api.mcp.audit.enabled=false", "api.mcp.audit.acknowledgeNoAudit=true")
	if val(e, "AINTERCEPT_MCP_AUDIT_ENABLED") != "false" || val(e, "AINTERCEPT_MCP_AUDIT_ACKNOWLEDGE_NO_AUDIT") != "true" {
		t.Errorf("acknowledged off: %v %v", e["AINTERCEPT_MCP_AUDIT_ENABLED"], e["AINTERCEPT_MCP_AUDIT_ACKNOWLEDGE_NO_AUDIT"])
	}
	if vols["mcp-audit-spool"] != nil || e["AINTERCEPT_MCP_AUDIT_SPOOL"] != nil {
		t.Error("audit off: still a spool")
	}
	for _, c := range []struct {
		set  []string
		want string
	}{
		{append(base, "api.mcp.audit.enabled=false"), "set api.mcp.audit.acknowledgeNoAudit=true"},
		{append(base, "api.mcp.sqlConcurrency=0"), "api.mcp.sqlConcurrency must be at least 1"},
	} {
		if out := renderFails(t, c.set...); !strings.Contains(out, c.want) {
			t.Errorf("%v: want %q, got %s", c.set, c.want, out)
		}
	}
}

// The API's role example in docs/MCP.md grants put on <prefix>/audit/mcp/ only,
// and no delete: the trail can be added to, never rewritten from the API.
func TestMCPDocsAuditRole(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join(chartDir, "..", "..", "..", "docs", "MCP.md"))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.SplitN(string(doc), "<!-- audit-role -->", 3)
	if len(parts) != 3 {
		t.Fatal("docs/MCP.md has no <!-- audit-role --> block")
	}
	var policy struct {
		Statement []struct {
			Effect   string
			Action   any
			Resource any
		}
	}
	block := strings.TrimSpace(parts[1])
	block = strings.TrimSuffix(strings.TrimPrefix(block, "```json"), "```")
	if err := json.Unmarshal([]byte(block), &policy); err != nil {
		t.Fatalf("the audit role example isn't JSON: %v", err)
	}
	list := func(v any) []string {
		switch x := v.(type) {
		case string:
			return []string{x}
		case []any:
			out := []string{}
			for _, s := range x {
				out = append(out, fmt.Sprint(s))
			}
			return out
		}
		return nil
	}
	puts := 0
	for _, s := range policy.Statement {
		for _, a := range list(s.Action) {
			if s.Effect == "Allow" && strings.Contains(a, "Delete") {
				t.Errorf("the role example allows %s", a)
			}
			if s.Effect != "Allow" || a != "s3:PutObject" {
				continue
			}
			puts++
			for _, r := range list(s.Resource) {
				if !strings.HasSuffix(r, "/audit/mcp/*") {
					t.Errorf("s3:PutObject on %s: the API puts under <prefix>/audit/mcp/ only", r)
				}
			}
		}
	}
	if puts != 1 {
		t.Errorf("the role example has %d s3:PutObject grants, want one (on <prefix>/audit/mcp/*)", puts)
	}
}
