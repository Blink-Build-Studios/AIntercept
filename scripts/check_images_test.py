"""Tests for check-images.py: python3 -I -m unittest discover -s scripts -p '*_test.py'"""
import importlib.util
import pathlib
import unittest

spec = importlib.util.spec_from_file_location("check_images", pathlib.Path(__file__).with_name("check-images.py"))
images = importlib.util.module_from_spec(spec)
spec.loader.exec_module(images)

PUBLIC = {"favicon.svg", "favicon-32.png"}
UI = ["app/ui/index.html", "app/ui/favicon.svg", "app/ui/favicon-32.png", "app/ui/assets/index-abc123.js", "app/ui/assets/plex-400.woff2"]
VENV = [
    "app/.venv/bin/python",
    "app/.venv/lib/python3.13/site-packages/aintercept_api/__init__.py",
    "app/.venv/lib/python3.13/site-packages/aintercept_api/endpoints.json",
    "app/.venv/lib/python3.13/site-packages/fastapi/routing.py",
]


class Problems(unittest.TestCase):
    def test_aintercept_is_the_binary_alone(self):
        self.assertEqual(images.problems("aintercept", ["aintercept"], PUBLIC), [])
        got = images.problems("aintercept", ["aintercept", "redact-interceptor", "rabbit-interceptor"], PUBLIC)
        self.assertEqual(len(got), 2)
        self.assertEqual(len(images.problems("aintercept", [], PUBLIC)), 1)  # and the binary is there

    def test_examples_are_the_two_interceptors(self):
        self.assertEqual(images.problems("aintercept-examples", ["redact-interceptor", "rabbit-interceptor"], PUBLIC), [])
        self.assertEqual(len(images.problems("aintercept-examples", ["redact-interceptor", "rabbit-interceptor", "aintercept"], PUBLIC)), 1)

    def test_the_api_image(self):
        self.assertEqual(images.problems("aintercept-api", VENV + UI, PUBLIC), [])

    def test_the_api_image_has_no_msw_worker(self):
        got = images.problems("aintercept-api", VENV + UI + ["app/ui/mockServiceWorker.js"], PUBLIC | {"mockServiceWorker.js"})
        self.assertEqual(len(got), 1)
        self.assertIn("mockServiceWorker.js", got[0])

    def test_the_api_image_has_no_tests_or_samples(self):
        for extra in (
            "app/ui/assets/Button.stories-abc.js",
            "app/ui/samples/people/complete.json",
            "app/.venv/lib/python3.13/site-packages/aintercept_api/tests/test_people.py",
            "app/.venv/lib/python3.13/site-packages/aintercept_api/samples/people.json",
            "app/.venv/lib/python3.13/site-packages/tests/__init__.py",  # a dependency's stray top-level tests
            "app/src/aintercept_api/__init__.py",  # the source tree, beside the installed package
            "app/tests/conftest.py",
        ):
            self.assertEqual(len(images.problems("aintercept-api", VENV + UI + [extra], PUBLIC)), 1, extra)

    def test_the_api_image_has_the_venv_and_the_ui(self):
        self.assertEqual(len(images.problems("aintercept-api", VENV, PUBLIC)), 1)
        self.assertEqual(len(images.problems("aintercept-api", UI, PUBLIC)), 1)


class FinalBase(unittest.TestCase):
    def test_the_default_target_is_the_last_stage(self):
        text = "FROM golang:1@sha256:x AS build\nRUN x\nFROM base:1@sha256:e AS examples\nFROM base:2@sha256:r\nCOPY a b\n"
        self.assertEqual(images.stage_base(text, None), "base:2@sha256:r")
        self.assertEqual(images.stage_base(text, "examples"), "base:1@sha256:e")

    def test_the_repo_s_targets_have_bases(self):
        for kind, (dockerfile, _, target) in images.IMAGES.items():
            text = (images.REPO / dockerfile).read_text()
            self.assertIn("@sha256:", images.stage_base(text, target), kind)


class PublishedDate(unittest.TestCase):
    TEXT = "# digest published 2026-11-24\nFROM python:3.13.18-slim@sha256:abc AS build\nFROM build\n"

    def test_the_recorded_date(self):
        self.assertEqual(images.recorded_date(self.TEXT, "python:3.13.18-slim@sha256:abc"), "2026-11-24")
        self.assertIsNone(images.recorded_date(self.TEXT, "other:1@sha256:def"))
        excepted = "# digest published 2026-12-08; security exception: GO-2026-7037\nFROM golang:1@sha256:abc\n"
        self.assertEqual(images.recorded_date(excepted, "golang:1@sha256:abc"), "2026-12-08")

    def test_the_image_is_no_newer_than_recorded(self):
        self.assertEqual(images.date_problems("2026-11-24T05:03:50.2Z", "2026-11-24"), [])
        self.assertEqual(images.date_problems("1970-01-01T00:00:00Z", "2026-08-21"), [])  # distroless: no date
        self.assertEqual(len(images.date_problems("2026-12-08T19:24:11Z", "2026-11-24")), 1)
        self.assertEqual(len(images.date_problems("2026-11-24T05:03:50Z", None)), 1)


if __name__ == "__main__":
    unittest.main()
