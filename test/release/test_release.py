"""发布版本门禁测试，不访问网络或上传资料。"""
import importlib.util
from pathlib import Path
import sys
import unittest

SCRIPTS = Path(__file__).resolve().parents[2] / "scripts"
sys.path.insert(0, str(SCRIPTS))
spec = importlib.util.spec_from_file_location("release", SCRIPTS / "release.py")
release = importlib.util.module_from_spec(spec)
spec.loader.exec_module(release)


class ReleasePolicyTest(unittest.TestCase):
    def test_minor_and_major_upgrade(self):
        for tag in ("v2.3.0", "v3.0.0"):
            self.assertEqual(release.decision(tag, ["v2.2.0", tag])["should_release"], "true")

    def test_patch_never_publishes_automatically(self):
        for tag in ("v2.3.1", "v2.3.9", "2.4.1"):
            self.assertEqual(release.decision(tag, ["v2.2.0"])["should_release"], "false")

    def test_patch_requires_explicit_manual_option(self):
        tags = ["v2.6.0", "v2.6.1"]
        self.assertEqual(release.decision("v2.6.1", tags)["should_release"], "false")
        self.assertEqual(release.decision("v2.6.1", tags, allow_patch=True)["should_release"], "true")

    def test_manual_patch_cannot_bypass_version_order(self):
        for tag, tags in (("v2.6.1", ["v2.7.0"]), ("v2.6.1", ["2.6.1"]), ("v2.6.1", ["v2.6.2"])):
            self.assertEqual(release.decision(tag, tags, allow_patch=True)["should_release"], "false")

    def test_repeat_and_downgrade_do_not_publish(self):
        for tag, tags in (("v2.3.0", ["v2.3.1"]), ("v2.3.0", ["v2.4.0"]), ("v2.3.0", ["2.3.0"])):
            self.assertEqual(release.decision(tag, tags)["should_release"], "false")

    def test_numeric_order(self):
        self.assertEqual(release.decision("v2.10.0", ["v2.9.9"])["should_release"], "true")

    def test_first_release(self):
        self.assertEqual(release.decision("v1.0.0", [])["should_release"], "true")

    def test_invalid_tags_rejected(self):
        for tag in ("v2.03.0", "v2.3", "v2.3.0-rc1", "v2.3.0\nname=other", "refs/heads/master"):
            with self.assertRaises(ValueError):
                release.decision(tag, [])


if __name__ == "__main__":
    unittest.main()
