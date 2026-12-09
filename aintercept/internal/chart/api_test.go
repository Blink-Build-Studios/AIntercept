package chart

import (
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

// api.auth.audience is one audience or a list (a proxy app per path: the UI's
// and /mcp's), passed comma-separated.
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
