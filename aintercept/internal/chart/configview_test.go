package chart

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/refresh"
)

// The configuration view (#148): the settings that decide what gets logged and
// how to read it, rendered by one helper (aintercept.configView) into the
// aintercept-config-view ConfigMap, which the API's MCP `config` tool and the
// workers' config_history read. Deny by default: every values.yaml key is
// either exposed or listed as excluded, and no secret ever reaches it.

const configViewName = "aintercept-config-view"

// kv is a --set flag: key=value (the secret-bearing keys' test values are
// fake; built this way so a scanner doesn't take a key name for a secret).
func kv(key, value string) string { return key + "=" + value }

// configView is the rendered view (config.json), less rendered_at (the render's
// clock), and the coverage lists (coverage.json).
func configView(t *testing.T, set ...string) (map[string]any, map[string]any) {
	t.Helper()
	cm := find(render(t, set...), "ConfigMap", configViewName)
	if cm == nil {
		t.Fatalf("no ConfigMap %s", configViewName)
	}
	var view, coverage map[string]any
	for key, into := range map[string]*map[string]any{"config.json": &view, "coverage.json": &coverage} {
		s, _ := get(cm, "data", key).(string)
		if err := json.Unmarshal([]byte(s), into); err != nil {
			t.Fatalf("%s: %v\n%s", key, err, s)
		}
	}
	if at, _ := view["rendered_at"].(string); len(at) != len("2006-01-02T15:04:05Z") || !strings.HasSuffix(at, "Z") {
		t.Errorf("rendered_at %q, want an RFC 3339 UTC time", view["rendered_at"])
	}
	delete(view, "rendered_at")
	// release and chart are Chart.yaml's appVersion and version, which the
	// release workflow bumps in a commit CI doesn't run on. They're checked
	// here and stand as placeholders in the goldens, or every release would
	// ship goldens naming the version before it.
	for key, field := range map[string]string{"release": "appVersion", "chart": "version"} {
		if want := chartField(t, field); view[key] != want {
			t.Errorf("%s %v, want Chart.yaml's %s %s", key, view[key], field, want)
		}
		view[key] = "Chart.yaml " + field
	}
	return view, coverage
}

// chartField is a top-level field of Chart.yaml (version, appVersion).
func chartField(t *testing.T, field string) string {
	t.Helper()
	chart, err := os.ReadFile(filepath.Join(chartDir, "Chart.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^` + field + `: "?([^"\n]+)"?$`).FindSubmatch(chart)
	if m == nil {
		t.Fatalf("Chart.yaml has no %s", field)
	}
	return string(m[1])
}

// The golden views: default values, new hosts on the catch-all, a removed
// built-in provider, and enforce scopes (go test ./internal/chart -update
// rewrites them).
func TestConfigViewGolden(t *testing.T) {
	allow := strings.Join(append(defaultAllowlist(t), newHosts...), `\,`)
	removed := strings.Join(without(defaultAllowlist(t), "generativelanguage.googleapis.com", "bzr.openai.com"), `\,`)
	for _, c := range []struct {
		name string
		set  []string
	}{
		{"default", nil},
		{"new-hosts", []string{"interception.allowlist=" + allow,
			"observer.pathProbe.targets[0]=*.wild.example.org=a.wild.example.org/health"}},
		{"removed-provider", []string{"interception.allowlist=" + removed}},
		{"enforce", []string{"interceptor.endpoint=ic.example:9100", "interceptor.content=true",
			"interceptor.enforce[0].host=api.anthropic.com", "interceptor.enforce[0].paths[0]=/v1/messages",
			kv("interceptor.tls.enabled", "true"), kv("interceptor.enforce[1].host", "api.openai.com"),
			kv("interceptor.serviceAccountToken.enabled", "true"), kv("interceptor.serviceAccountToken.audience", "ic"),
			"interceptionMode=full", "retention.chatterDays=3", "observer.pathProbe.enabled=false"}},
		{"override", []string{"override.enabled=true", "override.aliases[0].host=anthropic.example.com",
			"override.aliases[0].upstream=api.anthropic.com", "override.organizations.anthropic[0]=org-example",
			"override.trustedProxies[0]=10.0.0.0/8"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			view, _ := configView(t, c.set...)
			got, err := json.MarshalIndent(view, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, '\n')
			file := filepath.Join("testdata", "configview-"+c.name+".golden.json")
			if *updateGolden {
				if err := os.WriteFile(file, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("%v (go test ./internal/chart -update writes it)", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("the view differs from %s (go test ./internal/chart -update, then review the diff):\n%s", file, got)
			}
		})
	}
}

// The view's facts, checked directly (the goldens hold the rest): each host's
// route, probe and enforce scope; removed providers; effective defaults; a
// secret's presence as a boolean only.
func TestConfigViewFields(t *testing.T) {
	view, _ := configView(t, "interception.allowlist="+strings.Join(append(without(defaultAllowlist(t), "bzr.openai.com"), newHosts...), `\,`),
		"interceptor.endpoint=ic.example:9100", "interceptor.enforce[0].host=api.anthropic.com",
		"interceptor.enforce[0].paths[0]=/v1/messages", kv("interceptor.tokenSecret", "ic-example"))
	hosts := map[string]map[string]any{}
	for _, h := range get(view, "intercepted", "allowlist").([]any) {
		m := h.(map[string]any)
		hosts[m["host"].(string)] = m
	}
	for host, want := range map[string]string{"api.anthropic.com": "dedicated", "new.example.com": "catchall", "*.wild.example.org": "catchall"} {
		if hosts[host]["route"] != want {
			t.Errorf("%s route %v, want %s", host, hosts[host]["route"], want)
		}
	}
	if p := hosts["new.example.com"]["probe"]; get(p, "mode") != "tls" {
		t.Errorf("a catch-all host's probe %v, want tls", p)
	}
	if p := hosts["*.wild.example.org"]["probe"]; get(p, "mode") != "none" {
		t.Errorf("a wildcard with no target %v, want none", p)
	}
	if p := hosts["chatgpt.com"]["probe"]; get(p, "mode") != "http" || get(p, "target") != "chatgpt.com/cdn-cgi/trace" {
		t.Errorf("chatgpt.com probe %v, want its target", p)
	}
	if p := hosts["api.anthropic.com"]["probe"]; get(p, "mode") != "http" || get(p, "target") != "api.anthropic.com/" {
		t.Errorf("api.anthropic.com probe %v, want http on /", p)
	}
	if e := hosts["api.anthropic.com"]["enforce"]; fmt.Sprint(get(e, "paths")) != "[/v1/messages]" {
		t.Errorf("api.anthropic.com enforce %v", e)
	}
	if e := hosts["api.openai.com"]["enforce"]; e != false {
		t.Errorf("api.openai.com enforce %v, want false (observe)", e)
	}
	if r := fmt.Sprint(get(view, "intercepted", "removed_builtin")); r != "[bzr.openai.com]" {
		t.Errorf("removed_builtin %s", r)
	}
	if get(view, "interceptor", "configured") != true || get(view, "interceptor", "auth") != "token" {
		t.Errorf("interceptor %v", view["interceptor"])
	}
	if get(view, "identity", "keyHashSalt", "configured") != true {
		t.Errorf("keyHashSalt %v", get(view, "identity", "keyHashSalt"))
	}
	if get(view, "release") == nil || get(view, "chart") == nil || get(view, "revision") == nil {
		t.Errorf("release, chart, revision: %v %v %v", view["release"], view["chart"], view["revision"])
	}
}

// The chatter channels the view reports when retention.chatterKinds is empty
// are the workers' own default.
func TestConfigViewChatterDefault(t *testing.T) {
	view, _ := configView(t)
	var got []string
	for _, k := range get(view, "recorded", "retention", "chatterKinds").([]any) {
		got = append(got, k.(string))
	}
	if !slices.Equal(got, refresh.DefaultChatterKinds) {
		t.Errorf("chatterKinds %v, want the workers' default %v", got, refresh.DefaultChatterKinds)
	}
	view, _ = configView(t, "retention.chatterKinds[0]=analytics")
	if k := fmt.Sprint(get(view, "recorded", "retention", "chatterKinds")); k != "[analytics]" {
		t.Errorf("a set list: %s", k)
	}
}

// Secrets never reach the view: with every secret-bearing value set to a
// sentinel, the sentinel appears nowhere in the ConfigMap.
func TestConfigViewHoldsNoSecret(t *testing.T) {
	const s = "SENTINEL0secret0VALUE"
	cm := find(render(t,
		"observer.keyHashSalt="+s+"salt",
		kv("observer.keyHashSaltSecret", s+"saltsecret"),
		kv("observer.keyHashSaltSecretsManagerId", s+"saltsm"),
		"interceptor.endpoint=ic.example:9100",
		kv("interceptor.tokenSecret", s+"tok"),
		"interceptor.tls.enabled=true", kv("interceptor.tls.secretName", s+"tls"),
		kv("objectStore.accessKeyId", s+"ak"), kv("objectStore.secretAccessKey", s+"sk"),
		kv("objectStore.existingSecret", s+"existing"),
		"objectStore.bucket="+s+"bucket", "objectStore.endpoint=https://"+strings.ToLower(s)+".example",
		kv("observer.identityDirectory.anthropic.adminKeySecret", s+"admin"),
		kv("interception.caSecretName", s+"ca"),
		"certsvc.kms.keyId="+s+"kms", "certsvc.kms.region="+s+"kmsregion",
		kv("postgres.existingSecret", s+"pg"), kv("imagePullSecret", s+"pull"),
		"api.enabled=true", "api.auth.jwtHeader=h", "api.auth.jwksUrl=https://team.example/certs", "api.auth.audience="+s+"aud",
	), "ConfigMap", configViewName)
	if cm == nil {
		t.Fatal("no config view")
	}
	b, _ := yaml.Marshal(cm)
	if strings.Contains(strings.ToLower(string(b)), strings.ToLower(s)) {
		t.Errorf("a secret-bearing value reached the config view:\n%s", b)
	}
}

// Deny by default: every top-level key of values.yaml, and every second-level
// key of one that's a map, is either exposed by the view or listed as
// excluded, with a reason. A new setting fails here until someone decides.
func TestConfigViewCoversEveryValue(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(chartDir, "values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := yaml.Unmarshal(b, &values); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for k, v := range values {
		if m, ok := v.(map[string]any); ok && len(m) > 0 {
			for k2 := range m {
				keys = append(keys, k+"."+k2)
			}
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	_, coverage := configView(t)
	exposed := map[string]bool{}
	for _, k := range coverage["exposed"].([]any) {
		exposed[k.(string)] = true
	}
	excluded, _ := coverage["excluded"].(map[string]any)
	for k, why := range excluded {
		if exposed[k] {
			t.Errorf("%s is both exposed and excluded", k)
		}
		if s, _ := why.(string); strings.TrimSpace(s) == "" {
			t.Errorf("%s is excluded with no reason", k)
		}
	}
	for _, k := range keys {
		if _, ok := excluded[k]; !exposed[k] && !ok {
			t.Errorf("values.yaml's %s is neither exposed by aintercept.configView nor excluded (_configview.tpl): decide which", k)
		}
	}
	for k := range exposed {
		if !slices.Contains(keys, k) {
			t.Errorf("the view lists %s as exposed, but values.yaml has no such key", k)
		}
	}
	for k := range excluded {
		if !slices.Contains(keys, k) {
			t.Errorf("the view lists %s as excluded, but values.yaml has no such key", k)
		}
	}
}

// The API and the workers read the view from the ConfigMap, mounted read-only
// at AINTERCEPT_CONFIG_VIEW; the workers roll when the view changes (so a
// config_history row is written), and know which images they run.
func TestConfigViewIsMounted(t *testing.T) {
	docs := render(t, "api.enabled=true")
	for _, d := range []struct{ deploy, container string }{{"api", "api"}, {"worker", "worker"}} {
		spec := get(find(docs, "Deployment", d.deploy), "spec", "template", "spec")
		c := byName(get(spec, "containers"))[d.container]
		if v := envOf(c)["AINTERCEPT_CONFIG_VIEW"]; v != "/etc/aintercept/config-view/config.json" {
			t.Errorf("%s: AINTERCEPT_CONFIG_VIEW %v", d.deploy, v)
		}
		m := byName(get(c, "volumeMounts"))["config-view"]
		if get(m, "mountPath") != "/etc/aintercept/config-view" || get(m, "readOnly") != true {
			t.Errorf("%s: config-view mount %v", d.deploy, m)
		}
		if n := get(byName(get(spec, "volumes"))["config-view"], "configMap", "name"); n != configViewName {
			t.Errorf("%s: config-view volume %v", d.deploy, n)
		}
	}
	sum := func(set ...string) any {
		return get(find(render(t, set...), "Deployment", "worker"), "spec", "template", "metadata", "annotations", "checksum/config-view")
	}
	a, b := sum(), sum("retention.days=30")
	if a == nil || a == b {
		t.Errorf("the workers' checksum/config-view %v, %v: want one that changes with the view", a, b)
	}
}

// The workers record the image refs in force (config_history's image columns).
func TestWorkerKnowsItsImages(t *testing.T) {
	docs := render(t, "api.enabled=true", "images.api.tag=v9.9.9", "images.aintercept.digest=sha256:abc")
	env := envOf(byName(get(find(docs, "Deployment", "worker"), "spec", "template", "spec", "containers"))["worker"])
	for name, want := range map[string]string{
		"AINTERCEPT_IMAGE_AINTERCEPT": "ghcr.io/blink-build-studios/aintercept@sha256:abc",
		"AINTERCEPT_IMAGE_API":        "ghcr.io/blink-build-studios/aintercept-api:v9.9.9",
	} {
		if env[name] != want {
			t.Errorf("%s = %v, want %s", name, env[name], want)
		}
	}
}

// The API's read-only Kubernetes access (#170's workloads tool): with MCP on,
// a namespaced Role with exactly get and list on pods, deployments, replicasets,
// statefulsets and events, bound to the API's own ServiceAccount, and the API
// the only pod that mounts a ServiceAccount token. A widening fails here.
func TestAPIRoleIsReadOnly(t *testing.T) {
	mcp := []string{"api.enabled=true", "api.mcp.enabled=true", "api.auth.jwtHeader=h",
		"api.auth.jwksUrl=https://team.example/certs", "api.auth.audience=a"}
	docs := render(t, mcp...)
	for _, d := range docs {
		if k := d["kind"]; k == "ClusterRole" || k == "ClusterRoleBinding" {
			t.Errorf("a %v: the API's access is namespaced", k)
		}
	}
	role := find(docs, "Role", "aintercept-api-workloads")
	if role == nil {
		t.Fatal("no Role for the API")
	}
	want := []any{
		map[string]any{"apiGroups": []any{""}, "resources": []any{"pods", "events"}, "verbs": []any{"get", "list"}},
		map[string]any{"apiGroups": []any{"apps"}, "resources": []any{"deployments", "replicasets", "statefulsets"}, "verbs": []any{"get", "list"}},
	}
	got, _ := json.Marshal(role["rules"])
	wantJSON, _ := json.Marshal(want)
	if !bytes.Equal(got, wantJSON) {
		t.Errorf("the API's Role rules are\n%s\nwant exactly\n%s", got, wantJSON)
	}
	rb := find(docs, "RoleBinding", "aintercept-api-workloads")
	if rb == nil {
		t.Fatal("no RoleBinding")
	}
	if get(rb, "roleRef", "kind") != "Role" || get(rb, "roleRef", "name") != "aintercept-api-workloads" {
		t.Errorf("roleRef %v", rb["roleRef"])
	}
	subjects, _ := rb["subjects"].([]any)
	if len(subjects) != 1 || get(subjects[0], "kind") != "ServiceAccount" || get(subjects[0], "name") != "aintercept-api" {
		t.Errorf("subjects %v: want the API's ServiceAccount alone", subjects)
	}
	for _, d := range docs {
		if d["kind"] != "Deployment" && d["kind"] != "StatefulSet" {
			continue
		}
		name := get(d, "metadata", "name")
		mount := get(d, "spec", "template", "spec", "automountServiceAccountToken")
		if name == "api" && mount != true {
			t.Errorf("the API doesn't mount its token (%v)", mount)
		}
		if name != "api" && mount != false {
			t.Errorf("%v mounts a ServiceAccount token (%v): only the API does", name, mount)
		}
	}

	// MCP off: no Role, no binding, and the API mounts no token either.
	docs = render(t, "api.enabled=true", "postgres.inCluster.enabled=true")
	if find(docs, "Role", "aintercept-api-workloads") != nil || find(docs, "RoleBinding", "aintercept-api-workloads") != nil {
		t.Error("a Role with MCP off")
	}
	for _, d := range docs {
		if (d["kind"] == "Deployment" || d["kind"] == "StatefulSet") && get(d, "spec", "template", "spec", "automountServiceAccountToken") != false {
			t.Errorf("%v mounts a ServiceAccount token with MCP off", get(d, "metadata", "name"))
		}
	}
}
