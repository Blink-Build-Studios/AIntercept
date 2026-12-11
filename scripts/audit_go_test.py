"""Tests for audit-go.py: python3 -I -m unittest discover -s scripts -p '*_test.py'"""
import importlib.util
import json
import pathlib
import unittest
from datetime import UTC, datetime

spec = importlib.util.spec_from_file_location("audit_go", pathlib.Path(__file__).with_name("audit-go.py"))
audit = importlib.util.module_from_spec(spec)
spec.loader.exec_module(audit)


def finding(osv, *frames):
    return {"finding": {"osv": osv, "fixed_version": "v9.9.9", "trace": list(frames)}}


MODULE = {"module": "golang.org/x/net", "version": "v0.61.0"}
PACKAGE = {**MODULE, "package": "golang.org/x/net/http2"}
CALLED = {**PACKAGE, "function": "writeChunk", "receiver": "*responseWriterState",
          "position": {"filename": "http2/server.go", "line": 2579}}
CALLER = {"module": "github.com/Blink-Build-Studios/aintercept/aintercept", "package": "x/internal/events",
          "function": "Emit", "position": {"filename": "internal/events/filesink.go", "line": 47}}


def stream(*objs):
    # govulncheck -format json writes indented objects one after another.
    return "\n".join(json.dumps(o, indent=2) for o in objs)


class Called(unittest.TestCase):
    def test_only_symbol_level_findings_count(self):
        out = stream({"config": {"go_version": "go1.26.12"}}, finding("GO-1", MODULE), finding("GO-2", PACKAGE),
                     finding("GO-3", CALLED, CALLER))
        self.assertEqual(audit.called(out), {"GO-3": "golang.org/x/net@v0.61.0 (fixed in v9.9.9), called from internal/events/filesink.go:47"})

    def test_every_place_it_is_called_is_kept(self):
        other = {**CALLER, "position": {"filename": "internal/probe/probe.go", "line": 193}}
        got = audit.called(stream(finding("GO-3", CALLED, CALLER), finding("GO-3", CALLED, other), finding("GO-3", CALLED, CALLER)))
        self.assertEqual(got["GO-3"].count("called from"), 2)

    def test_nothing_called(self):
        self.assertEqual(audit.called(stream({"config": {}}, finding("GO-1", MODULE))), {})


class ModuleAge(unittest.TestCase):
    NOW = datetime(2026, 12, 11, tzinfo=UTC)
    MODS = [
        {"Path": "example.com/main", "Main": True},
        {"Path": "golang.org/x/text", "Version": "v0.44.0", "Time": "2026-11-09T16:29:39Z"},
        {"Path": "golang.org/x/net", "Version": "v0.64.0", "Time": "2026-12-08T21:49:24Z"},
        {"Path": "example.com/local", "Version": "v0.0.0"},  # a replace directory: no release time
    ]

    def test_an_under_age_module_fails(self):
        errs = audit.module_age_errors(self.MODS, {}, self.NOW)
        self.assertEqual(len(errs), 1)
        self.assertIn("golang.org/x/net@v0.64.0", errs[0])

    def test_a_security_exception_allows_it(self):
        self.assertEqual(audit.module_age_errors(self.MODS, {"golang.org/x/net": ["GO-2026-7052"]}, self.NOW), [])

    def test_an_exception_without_advisories_does_not(self):
        self.assertEqual(len(audit.module_age_errors(self.MODS, {"golang.org/x/net": None}, self.NOW)), 1)

    def test_only_go_mod_s_requirements_count(self):
        # go list -m all also lists modules in the graph that nothing builds (x/net's own requirements).
        mods = self.MODS + [{"Path": "golang.org/x/crypto", "Version": "v0.60.0", "Time": "2026-12-04T22:11:39Z"}]
        self.assertEqual(len(audit.module_age_errors(mods, {}, self.NOW, {"golang.org/x/net", "golang.org/x/text"})), 1)
        self.assertEqual(audit.requires("require (\n\tgolang.org/x/net v0.64.0 // indirect\n)\nrequire a.b/c v1.0.0\n"),
                         {"golang.org/x/net", "a.b/c"})

    def test_fourteen_days_is_old_enough(self):
        mods = [{"Path": "a.b/c", "Version": "v1.0.0", "Time": "2026-11-27T00:00:00Z"}]
        self.assertEqual(audit.module_age_errors(mods, {}, self.NOW), [])


if __name__ == "__main__":
    unittest.main()
