#!/usr/bin/env bash
# End-to-end test of the Interceptor (docs/INTERCEPTOR.md) through a real
# Envoy: builds and starts test/interceptor's stack (Envoy with the observing
# and enforcing filters, the observer, the example redact Interceptor, the
# fixture, and a second observer with the suite's own Interceptor), and the
# catch-all stack (the chart's Envoy config, rendered here with test hosts in
# interception.allowlist; needs helm and openssl), runs aintercept/internal/e2e
# against it, and tears it down. Also the override stack (the chart's config
# again, with override mode on).
#   KEEP=1 leaves the stack running.
#   INTERCEPTOR_COMPOSE_OVERRIDE=<compose file> runs your own Interceptor as the
#   `redact` service instead (path relative to the repo root; the tests expect
#   the example's rules: redact "silly clown" both ways, and answer
#   "forbidden-model" with a refusal at call start).
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIR="$ROOT/test/interceptor"
rm -rf "$DIR/out" && mkdir -p "$DIR/out"

# The catch-all: test certificates (an interception CA for certsvc, an
# upstream CA Envoy trusts and one it doesn't), and the chart's Envoy config
# with test hosts added to the default allowlist, resolving upstreams through
# Docker's DNS.
for bin in helm openssl; do
  command -v "$bin" >/dev/null || { echo "test-interceptor: needs $bin (the catch-all test renders the chart)" >&2; exit 1; }
done
CA="$DIR/out/catchall"
mkdir -p "$CA/ca" "$CA/upstream" "$CA/untrusted"
ca() { # ca <dir> <name>: a self-signed CA, <dir>/ca.{crt,key}
  openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=$2" -keyout "$1/ca.key" -out "$1/ca.crt" \
    -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign,cRLSign" 2>/dev/null
}
sign() { # sign <ca dir> <out prefix> <extensions> <subject>: a key and a certificate signed by the CA
  openssl req -newkey rsa:2048 -nodes -subj "/CN=$4" -keyout "$2.key" -out "$2.csr" 2>/dev/null
  printf '%b\n' "$3" >"$2.ext"
  openssl x509 -req -in "$2.csr" -CA "$1/ca.crt" -CAkey "$1/ca.key" -CAcreateserial -days 2 -extfile "$2.ext" -out "$2.crt" 2>/dev/null
  rm -f "$2.csr" "$2.ext"
}
LEAF='basicConstraints=CA:FALSE\nkeyUsage=critical,digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth'
ca "$CA" "e2e interception root"
sign "$CA" "$CA/ca/intermediate-ca" 'basicConstraints=critical,CA:TRUE,pathlen:0\nkeyUsage=critical,keyCertSign,cRLSign' "e2e interception intermediate"
cp "$CA/ca.crt" "$CA/ca/root-ca.crt"
cat "$CA/ca/intermediate-ca.crt" "$CA/ca.crt" >"$CA/ca/ca-chain.crt"
ca "$CA/upstream" "e2e upstream CA"
sign "$CA/upstream" "$CA/upstream/leaf" "$LEAF\nsubjectAltName=DNS:new.example.test,DNS:*.wild.example.test,DNS:api.anthropic.com,DNS:chatgpt.com" new.example.test
ca "$CA/untrusted" "e2e untrusted CA"
sign "$CA/untrusted" "$CA/untrusted/leaf" "$LEAF\nsubjectAltName=DNS:untrusted.example.test" untrusted.example.test
chmod -R a+rX "$CA"
DEFAULT_ALLOWLIST="$(sed -n 's/^  allowlist: "\(.*\)"$/\1/p' "$ROOT/deploy/helm/aintercept/values.yaml")"
export CATCHALL_ALLOWLIST="$DEFAULT_ALLOWLIST,new.example.test,*.wild.example.test,untrusted.example.test,wrongname.example.test"
cat >"$CA/values.yaml" <<VALUES
interception: { allowlist: "$CATCHALL_ALLOWLIST" }
envoy: { upstreamDnsResolvers: ["127.0.0.11"] }
objectStore: { bucket: e2e, region: us-east-1 }
observer: { keyHashSalt: e2e-salt }
cloud: aws
postgres: { caConfigMap: e2e }
VALUES
helm template t "$ROOT/deploy/helm/aintercept" -f "$CA/values.yaml" --show-only templates/envoy.yaml |
  awk '/^  envoy.yaml: \|/ { on = 1; next } on && /^---/ { exit } on { sub(/^    /, ""); print }' >"$CA/envoy.yaml"
grep -q 'name: catchall' "$CA/envoy.yaml" || { echo "test-interceptor: the rendered Envoy config has no catch-all" >&2; exit 1; }
# Override mode (docs/OVERRIDE.md): the same chart with override on, three
# aliases (two dedicated upstreams, one the catch-all's), enforce on
# api.anthropic.com/v1/messages, and the tunnel's address as its trusted proxy.
OV="$DIR/out/override"
mkdir -p "$OV"
cat "$CA/values.yaml" >"$OV/values.yaml"
cat >>"$OV/values.yaml" <<VALUES
interceptor:
  endpoint: redact:9100
  enforce: [{ host: api.anthropic.com, paths: ["/v1/messages"] }]
override:
  enabled: true
  aliases:
    - { host: claude.e2e.example.com, upstream: api.anthropic.com }
    - { host: codex.e2e.example.com, upstream: chatgpt.com }
    - { host: new.e2e.example.com, upstream: new.example.test }
  organizations: { anthropic: [e2e-org], chatgpt: [e2e-workspace] }
  trustedProxies: ["10.250.0.10/32"]
VALUES
helm template t "$ROOT/deploy/helm/aintercept" -f "$OV/values.yaml" --show-only templates/envoy.yaml >"$OV/rendered.yaml"
awk '/^  envoy.yaml: \|/ { on = 1; next } on && /^---/ { exit } on { sub(/^    /, ""); print }' "$OV/rendered.yaml" >"$OV/envoy.yaml"
grep -q 'name: override_listener' "$OV/envoy.yaml" || { echo "test-interceptor: the rendered Envoy config has no override listener" >&2; exit 1; }
# The observer's aliases, as the chart renders them for it.
OVERRIDE_ALIASES="$(sed -n 's/.*name: OBSERVER_OVERRIDE_ALIASES, value: "\(.*\)" }.*/\1/p' "$OV/rendered.yaml")"
[ -n "$OVERRIDE_ALIASES" ] || { echo "test-interceptor: the rendered observer has no override aliases" >&2; exit 1; }
export OVERRIDE_ALIASES
FILES=(-f "$DIR/compose.yml")
if [ -n "${INTERCEPTOR_COMPOSE_OVERRIDE:-}" ]; then
  FILES+=(-f "$(cd "$ROOT" && cd "$(dirname "$INTERCEPTOR_COMPOSE_OVERRIDE")" && pwd)/$(basename "$INTERCEPTOR_COMPOSE_OVERRIDE")")
fi
dc() { docker compose --project-directory "$DIR" "${FILES[@]}" "$@"; }
cleanup() { [ "${KEEP:-}" = 1 ] || dc down -v >/dev/null 2>&1 || true; }
trap cleanup EXIT
dc up -d --build --wait --wait-timeout 180 2>/dev/null || dc up -d --build
for _ in $(seq 1 60); do
  curl -sf -o /dev/null -H 'Host: observe.test' http://localhost:10000/ && break
  sleep 1
done
for _ in $(seq 1 60); do
  curl -sf -o /dev/null --cacert "$CA/ca/root-ca.crt" --resolve new.example.test:10443:127.0.0.1 https://new.example.test:10443/ && break
  sleep 1
done
for _ in $(seq 1 60); do
  curl -sf -o /dev/null -H 'Host: new.e2e.example.com' http://localhost:18080/ && break
  sleep 1
done
cd "$ROOT/aintercept"
E2E_COMPOSE_FILES="${FILES[*]}" E2E_COMPOSE_DIR="$DIR" E2E_EVENTS="$DIR/out/events.ndjson" go test -tags e2e -count=1 -v ./internal/e2e/
