"""The reference Terraform modules' bucket lifecycle rules (deploy/terraform/aws, digitalocean):
python3 -I -m unittest discover -s scripts -p '*_test.py'

- No rule that matches the MCP audit trail (<prefix>/audit/) expires it sooner than audit_retention_days
  (365 by default): S3 and Spaces apply the shortest expiration that matches, so a catch-all would cut it.
- Every prefix the system writes under <prefix>/ (found in the observer's and the API's source) has a
  rule, and each keeps the expiry it had under the old catch-all: retention_days, and raw/ and envoy-log/
  also raw_retention_days (the shorter wins).
"""
import pathlib, re, unittest

ROOT = pathlib.Path(__file__).resolve().parents[1]
MODULES = {"aws": "rule", "digitalocean": "lifecycle_rule"}

# Each prefix's expirations: the variables of the rules that match it (the shortest one applies).
EXPECTED = {
    "raw": {"retention_days", "raw_retention_days"},
    "envoy-log": {"retention_days", "raw_retention_days"},
    "schema-samples": {"retention_days"},
    "observer-stats": {"retention_days"},
    "audit": {"audit_retention_days"},
}

# How the observer and the API build an object key under the deployment's prefix: Sprintf("%s<name>/"),
# prefix + "/<name>", withSlash(prefix) + "<name>/", f"{prefix}<name>/".
WRITES = re.compile(
    r'"%s([a-z][a-z-]+)/'
    r'|[Pp]refix\)? *\+ *"/?([a-z][a-z-]+)/?"'
    r'|\{(?:self\.)?(?:prefix|p)\}([a-z][a-z-]+)/'
    r'|AUDIT_DIR = "([a-z][a-z-]+)/'
)
SOURCES = ["aintercept/internal", "aintercept/cmd", "api/src"]


def blocks(text, keyword):
    """Each `keyword {` block's body, braces matched."""
    out = []
    for m in re.finditer(r"(?m)^\s*" + keyword + r"\s*\{", text):
        depth, i = 1, m.end()
        while depth:
            depth += {"{": 1, "}": -1}.get(text[i], 0)
            i += 1
        out.append(text[m.end():i - 1])
    return out


def rules(module):
    """Each lifecycle rule: its id, its prefix (None: the whole bucket), its expiration's days, enabled."""
    text = (ROOT / "deploy/terraform" / module / "main.tf").read_text()
    out = []
    for body in blocks(text, MODULES[module]):
        prefix = re.search(r'prefix\s*=\s*"([^"]*)"', body)
        days = re.search(r"days\s*=\s*(\S+)", body)
        out.append({
            "id": re.search(r'id\s*=\s*"([^"]+)"', body)[1],
            "prefix": prefix[1] if prefix else None,
            "days": days[1].removeprefix("var.") if days else None,
            "enabled": bool(re.search(r'status\s*=\s*"Enabled"|enabled\s*=\s*true', body)),
        })
    return out


def default(module, name):
    text = (ROOT / "deploy/terraform" / module / "variables.tf").read_text()
    m = re.search(r'variable "' + name + r'"\s*\{(.*?)\n\}', text, re.S)
    return int(re.search(r"default\s*=\s*(\d+)", m[1])[1]) if m else None


def matching(rs, key):
    return [r for r in rs if r["enabled"] and (r["prefix"] is None or key.startswith(r["prefix"]))]


def written():
    """The prefixes the observer and the API write under the deployment's prefix."""
    names = set()
    for src in SOURCES:
        for f in (ROOT / src).rglob("*"):
            if f.suffix not in (".go", ".py") or f.name.endswith("_test.go") or "test" in f.parts:
                continue
            for m in WRITES.finditer(f.read_text(errors="replace")):
                names.add(next(g for g in m.groups() if g))
    return names


class Lifecycle(unittest.TestCase):
    def test_the_audit_trail_outlives_every_other_rule(self):
        for module in MODULES:
            rs = rules(module)
            self.assertEqual(default(module, "audit_retention_days"), 365, module)
            hits = matching(rs, "${var.prefix}/audit/mcp/2026-01-01/00/api-0-1-000001.ndjson.gz")
            self.assertTrue(hits, f"{module}: no rule expires the audit trail")
            shorter = [r["id"] for r in hits if r["days"] != "audit_retention_days"]
            self.assertEqual(shorter, [], f"{module}: these rules reach audit/ and can expire it sooner")
            self.assertEqual([r["id"] for r in rs if r["prefix"] is None], [], f"{module}: a catch-all rule")

    def test_every_written_prefix_keeps_its_expiry(self):
        found = written()
        self.assertTrue({"raw", "schema-samples", "observer-stats", "envoy-log", "audit"} <= found, found)
        self.assertEqual(found - EXPECTED.keys(), set(), "a prefix the system writes has no lifecycle rule here")
        for module in MODULES:
            rs = rules(module)
            for name, want in EXPECTED.items():
                got = {r["days"] for r in matching(rs, f"${{var.prefix}}/{name}/x")}
                self.assertEqual(got, want, f"{module}: {name}/")

    def test_the_parser_sees_a_catch_all(self):
        text = 'rule {\n  id = "all"\n  status = "Enabled"\n  expiration {\n    days = var.retention_days\n  }\n}\n'
        (body,) = blocks(text, "rule")
        self.assertIn("days = var.retention_days", body)
        self.assertIsNone(re.search(r'prefix\s*=\s*"([^"]*)"', body))


if __name__ == "__main__":
    unittest.main()
