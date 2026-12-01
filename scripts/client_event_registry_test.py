"""Tests for client_event_registry.py: python3 -I -m unittest discover -s scripts -p '*_test.py'"""
import gzip, json, os, tempfile, unittest

import client_event_registry as reg


def sample(host, path, reason, skeleton, truncated=False):
    req = {"kind": "json", "skeleton": skeleton}
    if truncated:
        req["truncated"] = True
    return {"phase": "complete", "host": host, "method": "POST", "path": path,
            "schema_fingerprint": {"reason": reason, "request": req}}


class FromSkeleton(unittest.TestCase):
    def test_paths_match_the_data(self):
        data = {"a": 1, "b": {"c": "x"}, "d": [{"e": 1}, {"f": True}], "g": [], "h": [1, 2]}
        skeleton = {"a": "int", "b": {"c": "str(<=8)"}, "d": {"array[2]": [{"e": "int"}, {"f": "bool"}]},
                    "g": {"array[0]": []}, "h": {"array[2]": ["int"]}}
        self.assertEqual(reg.paths(reg.from_skeleton(skeleton)), reg.paths(data))

    def test_a_real_key_named_like_an_array_beside_others_is_kept(self):
        self.assertEqual(reg.paths(reg.from_skeleton({"array[1]": "int", "x": "int"})), {"array[1]", "x"})


class SampleEvent(unittest.TestCase):
    def test_claude_code_event(self):
        got = reg.sample_event(sample("api.anthropic.com", "/api/event_logging/v2/batch#tengu_x", "new_client_event", {"a": "int"}))
        self.assertEqual(got, ("claude_code", "tengu_x", {"a": "int"}))

    def test_claude_web_events_and_rum(self):
        self.assertEqual(reg.sample_event(sample("claude.ai", "/api/event_logging/v2/batch#desktop_x", "new_client_event", {}))[0], "claude_web")
        got = reg.sample_event(sample("claude.ai", "/api/v2/rum?ddsource=browser#action:custom", "new_client_event_fields", {"a": "int"}))
        self.assertEqual(got[:2], ("claude_web", "action:custom"))

    def test_skipped(self):
        for e in (
            sample("api.anthropic.com", "/v1/messages", "no_usage", {"a": "int"}),  # not a client event
            sample("api.anthropic.com", "/api/event_logging/v2/batch#x", "new_client_event", {"a": "int"}, truncated=True),
            sample("api.example.com", "/unknown#x", "new_client_event", {"a": "int"}),  # no client source
            sample("api.anthropic.com", "/api/event_logging/v2/batch#x", "new_client_event", "str(<=8)"),
            {"phase": "client_event"},
        ):
            self.assertIsNone(reg.sample_event(e), e)


class MergeFromSamples(unittest.TestCase):
    def test_samples_add_names_and_fields_never_remove(self):
        with tempfile.TemporaryDirectory() as d:
            regdir, data = os.path.join(d, "reg"), os.path.join(d, "schema-samples")
            os.makedirs(regdir), os.makedirs(data)
            with open(os.path.join(regdir, "claude_code.json"), "w") as fh:
                json.dump({"common": [], "events": {"known": ["old"]}}, fh)
            lines = [
                sample("api.anthropic.com", "/api/event_logging/v2/batch#known", "new_client_event_fields", {"new": {"array[1]": [{"x": "int"}]}}),
                sample("api.anthropic.com", "/api/event_logging/v2/batch#brand_new", "new_client_event", {"y": "bool"}),
            ]
            with gzip.open(os.path.join(data, "s.ndjson.gz"), "wt") as fh:
                fh.write("\n".join(json.dumps(l) for l in lines) + "\n")
            observed = {}
            for source, name, d_ in reg.events_from([data]):
                observed.setdefault(name, set()).update(reg.paths(d_))
            reg.merge(os.path.join(regdir, "claude_code.json"), observed)
            with open(os.path.join(regdir, "claude_code.json")) as fh:
                got = json.load(fh)["events"]
            self.assertEqual(got, {"known": ["new[].x", "old"], "brand_new": ["y"]})


if __name__ == "__main__":
    unittest.main()
