"""Tests for check-pins.py: python3 -I -m unittest discover -s scripts -p '*_test.py'"""
import importlib.util
import pathlib
import unittest
from datetime import UTC, datetime

spec = importlib.util.spec_from_file_location("check_pins", pathlib.Path(__file__).with_name("check-pins.py"))
pins = importlib.util.module_from_spec(spec)
spec.loader.exec_module(pins)

DIGEST = "@sha256:" + "a" * 64
SHA = "b" * 40
NOW = datetime(2026, 12, 11, tzinfo=UTC)
OLD = "# digest published 2026-11-24\n"  # 17 days before NOW


class DockerfileFroms(unittest.TestCase):
    def test_pinned_by_digest(self):
        text = f"{OLD}FROM --platform=$BUILDPLATFORM golang:1.26.12-bookworm{DIGEST} AS build\nRUN x\n\n{OLD}FROM gcr.io/distroless/static-debian12:nonroot{DIGEST}\n"
        self.assertEqual(pins.dockerfile_errors("Dockerfile", text, NOW), [])

    def test_a_digest_needs_its_published_date(self):
        # The release-age rule, offline: the date is recorded beside the digest.
        errs = pins.dockerfile_errors("Dockerfile", f"# a builder\nFROM golang:1.26.12-bookworm{DIGEST}\n", NOW)
        self.assertEqual(len(errs), 1)
        self.assertIn("digest published", errs[0])

    def test_a_digest_under_14_days_old_fails(self):
        for day, n in (("2026-11-27", 0), ("2026-11-28", 1), ("2026-12-08", 1)):
            text = f"# digest published {day}\nFROM golang:1.26.12-bookworm{DIGEST}\n"
            self.assertEqual(len(pins.dockerfile_errors("Dockerfile", text, NOW)), n, day)

    def test_a_security_exception_allows_an_under_age_digest(self):
        # The owner's rule: a security fix may override the age rule, recorded with its advisories.
        text = f"# digest published 2026-12-08; security exception: GO-2026-7037, CVE-2026-1234\nFROM golang:1.26.12-bookworm{DIGEST}\n"
        self.assertEqual(pins.dockerfile_errors("Dockerfile", text, NOW), [])

    def test_an_exception_without_an_advisory_fails(self):
        for tail in ("; security exception:", "; security exception: urgent", "; security exception: GO-2026", "; because"):
            text = f"# digest published 2026-12-08{tail}\nFROM golang:1.26.12-bookworm{DIGEST}\n"
            self.assertEqual(len(pins.dockerfile_errors("Dockerfile", text, NOW)), 1, tail)

    def test_advisories(self):
        self.assertEqual(pins.advisories(" GO-2026-7037, GHSA-abcd-1234-wxyz ,CVE-2026-97048"),
                         ["GO-2026-7037", "GHSA-abcd-1234-wxyz", "CVE-2026-97048"])
        for bad in ("", "GO-2026-7037,", "GO-2026-7037 GO-2026-7039", "soon"):
            self.assertIsNone(pins.advisories(bad), bad)

    def test_a_floating_tag_fails(self):
        for ref in ("golang:1.26-bookworm", "python:3.13-slim", "node", "gcr.io/distroless/static-debian12:nonroot"):
            errs = pins.dockerfile_errors("Dockerfile", f"FROM {ref} AS build\n")
            self.assertEqual(len(errs), 1, ref)
            self.assertIn(ref, errs[0])

    def test_a_digest_without_a_tag_fails(self):
        # The tag says what it is; the digest is what it's pinned to.
        self.assertEqual(len(pins.dockerfile_errors("Dockerfile", f"{OLD}FROM golang{DIGEST}\n", NOW)), 1)

    def test_earlier_stages_and_scratch_need_no_pin(self):
        text = f"{OLD}FROM golang:1.26.12-bookworm{DIGEST} AS Build\nFROM build AS examples\nFROM BUILD\nFROM scratch\n"
        self.assertEqual(pins.dockerfile_errors("Dockerfile", text, NOW), [])

    def test_a_variable_image_fails(self):
        self.assertEqual(len(pins.dockerfile_errors("Dockerfile", "ARG BASE\nFROM $BASE\n")), 1)

    def test_case_and_continuations(self):
        text = f"from golang:1.26-bookworm \\\n  AS build\n"
        self.assertEqual(len(pins.dockerfile_errors("Dockerfile", text)), 1)

    def test_one_go_builder_everywhere(self):
        a = f"golang:1.26.12-bookworm{DIGEST}"
        b = "golang:1.26.11-bookworm@sha256:" + "c" * 64
        self.assertEqual(pins.go_builder_errors({"x/Dockerfile": f"FROM {a}\n", "y/Dockerfile": f"FROM {a} AS b\n"}), [])
        errs = pins.go_builder_errors({"x/Dockerfile": f"FROM {a}\n", "y/Dockerfile": f"FROM {b}\n"})
        self.assertEqual(len(errs), 1)

    def test_the_repo_s_dockerfiles_are_found_and_pass(self):
        files = pins.dockerfiles()
        self.assertIn("aintercept/Dockerfile", files)
        self.assertIn("api/Dockerfile", files)
        self.assertFalse([f for f in files if "node_modules" in f])
        for path, text in files.items():
            self.assertEqual(pins.dockerfile_errors(path, text), [], path)


class GoModExceptions(unittest.TestCase):
    GOMOD = """module example.com/m

go 1.26.0

require github.com/a/b v1.2.3 // security exception: GO-2026-0001

require (
	github.com/c/d v1.0.0
	golang.org/x/net v0.64.0 // indirect; security exception: GO-2026-7051, GO-2026-7052
	golang.org/x/text v0.44.0 // indirect
)
"""

    def test_exceptions_by_module(self):
        self.assertEqual(pins.gomod_exceptions(self.GOMOD),
                         {"github.com/a/b": ["GO-2026-0001"], "golang.org/x/net": ["GO-2026-7051", "GO-2026-7052"]})
        self.assertEqual(pins.gomod_errors("go.mod", self.GOMOD), [])

    def test_an_exception_without_an_advisory_fails(self):
        for tail in ("// indirect; security exception:", "// security exception: urgent"):
            text = f"require golang.org/x/net v0.64.0 {tail}\n"
            self.assertIsNone(pins.gomod_exceptions(text)["golang.org/x/net"], tail)
            self.assertEqual(len(pins.gomod_errors("go.mod", text)), 1, tail)

    def test_the_repo_s_go_mods_pass(self):
        for m in ("aintercept", "fixture"):
            self.assertEqual(pins.gomod_errors(f"{m}/go.mod", (pins.REPO / m / "go.mod").read_text()), [], m)


class WorkflowUses(unittest.TestCase):
    def test_pinned_to_a_commit_with_the_version(self):
        text = f"    steps:\n      - uses: actions/checkout@{SHA} # v4.4.0\n        with:\n          ref: main\n"
        self.assertEqual(pins.workflow_errors("ui.yml", text), [])

    def test_a_tag_or_branch_fails(self):
        for ref in ("v4", "v4.4.0", "main", SHA[:12]):
            errs = pins.workflow_errors("ui.yml", f"      - uses: actions/checkout@{ref} # v4.4.0\n")
            self.assertEqual(len(errs), 1, ref)

    def test_a_sha_without_its_version_fails(self):
        self.assertEqual(len(pins.workflow_errors("ui.yml", f"      - uses: actions/checkout@{SHA}\n")), 1)
        self.assertEqual(len(pins.workflow_errors("ui.yml", f"      - uses: actions/checkout@{SHA} # pinned\n")), 1)

    def test_quoted_and_non_step_uses(self):
        text = f"  call:\n    uses: 'org/repo/.github/workflows/x.yml@{SHA}' # v1.0.0\n"
        self.assertEqual(pins.workflow_errors("ui.yml", text), [])

    def test_local_actions_and_docker_digests(self):
        self.assertEqual(pins.workflow_errors("ui.yml", "      - uses: ./.github/actions/setup\n"), [])
        self.assertEqual(pins.workflow_errors("ui.yml", f"      - uses: docker://alpine:3.20{DIGEST}\n"), [])
        self.assertEqual(len(pins.workflow_errors("ui.yml", "      - uses: docker://alpine:3.20\n")), 1)

    def test_the_repo_s_workflows_pass(self):
        wfs = sorted((pins.REPO / ".github" / "workflows").glob("*.yml"))
        self.assertTrue(wfs)
        for wf in wfs:
            self.assertEqual(pins.workflow_errors(wf.name, wf.read_text()), [], wf.name)


if __name__ == "__main__":
    unittest.main()
