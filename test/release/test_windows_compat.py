"""检查兼容补丁来源完整性，不下载 SDK 或访问用户文件。"""
import importlib.util
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch


ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
spec = importlib.util.spec_from_file_location("windows_compat", ROOT / "scripts/windows_compat.py")
compat = importlib.util.module_from_spec(spec)
spec.loader.exec_module(compat)


class WindowsCompatTest(unittest.TestCase):
    def test_pinned_sources_and_official_archives(self):
        configuration = compat.specification()
        self.assertEqual(len(configuration["revision"]), 40)
        self.assertEqual(set(configuration["archives"]), {"darwin/arm64", "linux/amd64"})
        for info in configuration["archives"].values():
            self.assertTrue(info["filename"].startswith(configuration["version"] + "."))
            self.assertEqual(len(info["sha256"]), 64)

    def test_modified_patch_is_rejected_before_execution(self):
        with tempfile.TemporaryDirectory() as temporary:
            vendor = Path(temporary)
            configuration = compat.specification()
            (vendor / "toolchain.json").write_text(json.dumps(configuration))
            for item in configuration["patches"]:
                (vendor / item["file"]).write_bytes(b"modified source")
            with patch.object(compat, "VENDOR", vendor):
                with self.assertRaisesRegex(ValueError, "补丁校验失败"):
                    compat.specification()

    def test_old_archives_cannot_enter_release_checksums(self):
        with tempfile.TemporaryDirectory() as temporary:
            output = Path(temporary)
            for name in compat.PACKAGES:
                (output / name).write_bytes(b"current package")
            compat.write_checksums(output)
            self.assertEqual(len((output / "SHA256SUMS").read_text().splitlines()), 2)
            (output / "old-package.zip").write_bytes(b"old package")
            with self.assertRaisesRegex(ValueError, "附件清单不一致"):
                compat.write_checksums(output)


if __name__ == "__main__":
    unittest.main()
