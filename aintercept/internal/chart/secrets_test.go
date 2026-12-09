package chart

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Secrets only ever live in Secrets. A secret's value never reaches a pod spec
// (env, args, command, annotations), where anything that can `get pods` reads
// it: the API's read-only Role does (#170's workloads tool). Literal values
// are rendered into a chart-managed Secret and read through secretKeyRef.

// secretValues are the values.yaml keys that hold a secret's value (not a
// reference to a Secret, which pod specs name by design).
var secretValues = []string{"observer.keyHashSalt", "objectStore.accessKeyId", "objectStore.secretAccessKey"}

// secretLike is a key name that holds a secret's value; a name ending in
// Secret, SecretName or SecretsManagerId is a reference.
var secretLike = regexp.MustCompile(`(?i)(salt|password|passwd|accesskeyid|secretaccesskey|apikey|adminkey|token|privatekey|credentials?)$`)

// Every key in values.yaml that looks like a secret's value is in
// secretValues, so the test below covers a new one.
func TestEverySecretValueIsCovered(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(chartDir, "values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := yaml.Unmarshal(b, &values); err != nil {
		t.Fatal(err)
	}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		m, ok := v.(map[string]any)
		if !ok {
			if leaf := prefix[strings.LastIndex(prefix, ".")+1:]; secretLike.MatchString(leaf) && !slices.Contains(secretValues, prefix) {
				t.Errorf("values.yaml's %s looks like a secret's value: render it into a Secret and add it to secretValues", prefix)
			}
			return
		}
		for k, x := range m {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			walk(p, x)
		}
	}
	walk("", values)
}

const sentinel = "SENTINEL0pod0spec0VALUE"

// With every secret-bearing value set to a sentinel, on both clouds and with
// every component on, the sentinel appears in no object but a Secret: never a
// workload's pod template (env, args, command, annotations), a ConfigMap or
// anything else.
func TestNoSecretInAPodSpec(t *testing.T) {
	everything := []string{"api.enabled=true", "api.mcp.enabled=true", "api.auth.jwtHeader=h",
		"api.auth.jwksUrl=https://team.example/certs", "api.auth.audience=a",
		"interceptor.endpoint=ic.example:9100", kv("interceptor.tokenSecret", "ic-example"),
		kv("observer.identityDirectory.anthropic.adminKeySecret", "admin-example")}
	for _, v := range secretValues {
		everything = append(everything, kv(v, sentinel+strings.ReplaceAll(v, ".", "")))
	}
	for name, set := range map[string][]string{
		"aws":          everything,
		"digitalocean": append(slices.Clone(everything), "cloud=digitalocean", "objectStore.endpoint=https://store.example", "postgres.inCluster.enabled=true"),
	} {
		t.Run(name, func(t *testing.T) {
			inSecret := false
			for _, d := range render(t, set...) {
				b, _ := yaml.Marshal(d)
				if !strings.Contains(string(b), sentinel) {
					continue
				}
				if d["kind"] == "Secret" {
					inSecret = true
					continue
				}
				t.Errorf("a secret's value is in %v %v:\n%s", d["kind"], get(d, "metadata", "name"), b)
			}
			if !inSecret {
				t.Error("no Secret holds the secret values: they must still reach the components")
			}
		})
	}
}

// A literal observer.keyHashSalt reaches the observer as before
// (OBSERVER_KEY_HASH_SALT), through the chart's Secret; keyHashSaltSecret and
// the Secrets Manager id keep their own paths, and then the chart makes no
// Secret. A changed salt still rolls the pods.
func TestKeyHashSaltFromASecret(t *testing.T) {
	observer := func(docs []map[string]any) map[string]any {
		return byName(get(find(docs, "Deployment", "envoy"), "spec", "template", "spec", "containers"))["observer"]
	}
	docs := render(t, kv("observer.keyHashSalt", "example-salt"))
	if ref := secretRef(observer(docs), "OBSERVER_KEY_HASH_SALT"); ref != "aintercept-key-hash-salt/salt" {
		t.Errorf("OBSERVER_KEY_HASH_SALT from %q, want aintercept-key-hash-salt/salt", ref)
	}
	s := find(docs, "Secret", "aintercept-key-hash-salt")
	if get(s, "stringData", "salt") != "example-salt" {
		t.Errorf("the salt's Secret: %v", s)
	}
	sum := func(salt string) any {
		return get(find(render(t, kv("observer.keyHashSalt", salt)), "Deployment", "envoy"),
			"spec", "template", "metadata", "annotations", "checksum/key-hash-salt")
	}
	if a, b := sum("example-salt"), sum("other-salt"); a == nil || a == b {
		t.Errorf("checksum/key-hash-salt %v, %v: a changed salt must roll the pods", a, b)
	}

	docs = render(t, kv("observer.keyHashSaltSecret", "my-salt"))
	if ref := secretRef(observer(docs), "OBSERVER_KEY_HASH_SALT"); ref != "my-salt/salt" {
		t.Errorf("keyHashSaltSecret: from %q", ref)
	}
	if find(docs, "Secret", "aintercept-key-hash-salt") != nil {
		t.Error("the chart made a salt Secret beside keyHashSaltSecret")
	}
	docs = render(t, kv("observer.keyHashSaltSecretsManagerId", "salt-id"))
	if env := envOf(observer(docs)); env["OBSERVER_KEY_HASH_SALT_SECRET_ID"] != "salt-id" || env["OBSERVER_KEY_HASH_SALT"] != nil {
		t.Errorf("the Secrets Manager id: %v", env)
	}
	if find(docs, "Secret", "aintercept-key-hash-salt") != nil {
		t.Error("the chart made a salt Secret beside the Secrets Manager id")
	}
}
