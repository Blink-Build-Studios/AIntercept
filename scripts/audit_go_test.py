"""Tests for audit-go.py: python3 -I -m unittest discover -s scripts -p '*_test.py'"""
import importlib.util
import json
import pathlib
import unittest
from datetime import date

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


class Failures(unittest.TestCase):
    TODAY = date(2026, 12, 11)

    def test_a_called_vulnerability_fails(self):
        self.assertEqual(len(audit.failures({"GO-3": "x"}, {}, self.TODAY)), 1)

    def test_an_exception_holds_until_its_date(self):
        exceptions = {"GO-3": ("2026-12-22", "fix too new")}
        self.assertEqual(audit.failures({"GO-3": "x"}, exceptions, self.TODAY), [])
        self.assertEqual(len(audit.failures({"GO-3": "x"}, exceptions, date(2026, 12, 22))), 1)

    def test_an_exception_no_longer_needed_fails(self):
        # Fixed: drop the exception, so it can't hide a later finding.
        self.assertEqual(len(audit.failures({}, {"GO-3": ("2026-12-22", "fix too new")}, self.TODAY)), 1)

    def test_the_repo_s_exceptions_are_dated(self):
        for osv, (until, why) in audit.EXCEPTIONS.items():
            self.assertRegex(osv, r"^GO-\d{4}-\d+$")
            date.fromisoformat(until)
            self.assertTrue(why)


if __name__ == "__main__":
    unittest.main()
