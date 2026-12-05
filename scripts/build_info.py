#!/usr/bin/env python3
"""校验版本身份，生成随包 BUILD_INFO.json。"""

import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess


VERSION = re.compile(r"v?(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)", re.ASCII)
RC = re.compile(VERSION.pattern + r"-rc\.[1-9]\d*", re.ASCII)


def validate(version, status):
    accepted = {
        "development": version == "dev",
        "preview": version == "dev" or VERSION.fullmatch(version),
        "prerelease": RC.fullmatch(version),
        "stable": VERSION.fullmatch(version),
    }
    if not accepted.get(status):
        raise ValueError(f"版本号和发布状态组合无效：{version!r} / {status!r}")


def archive_name(stem, version, status):
    validate(version, status)
    if version != "dev":
        stem = "searchExcel_" + version + "_" + status + "_" + stem[len("searchExcel_"):]
    return stem + ".zip"


def git(root, *args):
    return subprocess.check_output(["git", *args], cwd=root, text=True, stderr=subprocess.DEVNULL).strip()


def source_identity(root, version, status):
    validate(version, status)
    try:
        commit = git(root, "rev-parse", "HEAD")
        dirty = bool(git(root, "status", "--porcelain"))
    except (OSError, subprocess.CalledProcessError):
        if version != "dev":
            raise ValueError("带版本号的构建需要 Git 标签和干净工作区") from None
        return {"source_commit": None, "source_dirty": None}
    if version != "dev":
        try:
            tagged = git(root, "rev-parse", "--verify", "refs/tags/" + version + "^{commit}")
        except subprocess.CalledProcessError:
            raise ValueError(f"找不到构建标签 {version}") from None
        if dirty or commit != tagged:
            raise ValueError(f"构建 {version} 需要位于该标签的干净检出")
    return {"source_commit": commit, "source_dirty": dirty}


def metadata(root, version, status, target, edition, binary):
    return {
        "version": version,
        "status": status,
        "target": target,
        "edition": edition,
        **source_identity(root, version, status),
        "binary_sha256": hashlib.sha256(binary.read_bytes()).hexdigest(),
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("version")
    parser.add_argument("status")
    parser.add_argument("--binary", type=Path)
    parser.add_argument("--target")
    parser.add_argument("--output", type=Path)
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[1]
    if args.binary is None:
        source_identity(root, args.version, args.status)
        return
    if not args.output or not args.target:
        parser.error("生成元信息须提供 --target 和 --output")
    info = metadata(root, args.version, args.status, args.target, "standard", args.binary)
    args.output.write_text(json.dumps(info, indent=2) + "\n", encoding="utf-8")


if __name__ == "__main__":
    main()
