"""通过合成程序包验证版本信息和发布校验。"""

import hashlib
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from zipfile import ZipFile

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "scripts"))
import build_info
import release


class BuildInfoTest(unittest.TestCase):
    def test_names_distinguish_release_status(self):
        stem = "searchExcel_linux_amd64"
        examples = {
            ("dev", "development"): "searchExcel_linux_amd64.zip",
            ("v2.8.22", "stable"): "searchExcel_v2.8.22_stable_linux_amd64.zip",
            ("v2.8.22-rc.2", "prerelease"): "searchExcel_v2.8.22-rc.2_prerelease_linux_amd64.zip",
            ("v2.8.22", "preview"): "searchExcel_v2.8.22_preview_linux_amd64.zip",
        }
        for (version, status), name in examples.items():
            with self.subTest(version=version, status=status):
                self.assertEqual(build_info.archive_name(stem, version, status), name)
        for version, status in (("dev", "stable"), ("v2.8.22-rc.1", "stable"), ("v2.8.22", "prerelease")):
            with self.subTest(version=version, status=status), self.assertRaises(ValueError):
                build_info.validate(version, status)

    def test_tagged_build_requires_exact_clean_checkout(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)

            def git(*args):
                subprocess.run(["git", *args], cwd=root, check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

            git("init", "-q")
            (root / "example.txt").write_text("initial", encoding="utf-8")
            git("add", "example.txt")
            git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--no-gpg-sign", "-qm", "initial")
            with self.assertRaisesRegex(ValueError, "找不到构建标签"):
                build_info.source_identity(root, "v2.8.22", "stable")
            git("tag", "v2.8.22")
            info = build_info.source_identity(root, "v2.8.22", "stable")
            self.assertRegex(info["source_commit"], r"^[0-9a-f]{40}$")
            self.assertFalse(info["source_dirty"])
            (root / "example.txt").write_text("modified", encoding="utf-8")
            with self.assertRaisesRegex(ValueError, "干净检出"):
                build_info.source_identity(root, "v2.8.22", "stable")
            git("add", "example.txt")
            git("-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--no-gpg-sign", "-qm", "other commit")
            with self.assertRaisesRegex(ValueError, "干净检出"):
                build_info.source_identity(root, "v2.8.22", "stable")

    def test_verifier_rejects_mismatched_identity_and_payload(self):
        tag = "v2.8.22"
        target = "linux_amd64"
        prefix = f"searchExcel_{target}/"
        commit = "a" * 40
        binary = b"synthetic executable"
        info = {
            "version": tag,
            "status": "stable",
            "edition": "standard",
            "target": "linux/amd64",
            "source_commit": commit,
            "source_dirty": False,
            "binary_sha256": hashlib.sha256(binary).hexdigest(),
        }
        materials = ("start.sh", "README.md", "docs/RELEASE_NOTES.md", "docs/THIRD_PARTY.md", "docs/xlsimport.md",
                     "licenses/xlsimport/LICENSE", "licenses/xlsimport/LICENSE-APACHE", "licenses/xlsimport/NOTICE",
                     "licenses/xlsimport/source/rows.go", "licenses/go/LICENSE")
        licenses = [{"module": "Go", "version": "go1.26.11", "files": ["go/LICENSE"]}]
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            path = root / build_info.archive_name(f"searchExcel_{target}", tag, "stable")

            def package(**overrides):
                with ZipFile(path, "w") as archive:
                    for material in materials:
                        archive.writestr(prefix + material, "test")
                    archive.writestr(prefix + "searchExcel", binary)
                    archive.writestr(prefix + "licenses/THIRD_PARTY.json", json.dumps(licenses))
                    archive.writestr(prefix + "BUILD_INFO.json", json.dumps({**info, **overrides}))

            package()
            release.verify(root, tag, "stable", commit, (target,))
            self.assertTrue((root / "SHA256SUMS").read_text(encoding="utf-8").strip().endswith(path.name))
            for field, value, error in (
                ("status", "preview", "状态"),
                ("source_commit", "b" * 40, "提交"),
                ("binary_sha256", "0" * 64, "SHA-256"),
            ):
                with self.subTest(field=field):
                    package(**{field: value})
                    with self.assertRaisesRegex(ValueError, error):
                        release.verify(root, tag, "stable", commit, (target,))
            path.rename(root / "searchExcel_linux_amd64.zip")
            with self.assertRaisesRegex(ValueError, "附件不完整"):
                release.verify(root, tag, "stable", commit, (target,))
