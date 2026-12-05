#!/usr/bin/env python3
"""发布辅助：主/次版本自动发布，补丁版本仅显式手动发布，校验原生附件并从目标标签生成发布说明。"""

import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import subprocess
import zipfile

from build_info import RC, archive_name, validate

VERSION = re.compile(r"v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)")
TARGETS = ("windows_amd64", "windows_arm64", "darwin_amd64", "darwin_arm64", "linux_amd64", "linux_arm64")


def version(tag):
    match = VERSION.fullmatch(tag)
    if not match:
        raise ValueError(f"不是正式版本标签：{tag}，请使用 vX.Y.Z")
    return tuple(int(part) for part in match.groups())


def decision(tag, existing_tags, allow_patch=False):
    current = version(tag)
    previous = []
    for candidate in existing_tags:
        if candidate != tag and VERSION.fullmatch(candidate):
            previous.append((version(candidate), candidate))
    previous_version, previous_tag = max(previous, default=((-1, -1, -1), ""))
    allowed = current > previous_version and ((current[2] == 0 and current[:2] > previous_version[:2]) or (allow_patch and current[2] > 0))
    if current[2] != 0:
        reason = "手动补丁发布，允许构建与发布" if allowed else "补丁版本不自动发布"
    elif not allowed:
        reason = "主/次版本未增长，跳过重复或倒退版本"
    else:
        reason = "主/次版本升级，允许构建与发布"
    return {"tag": tag, "previous": previous_tag, "should_release": str(allowed).lower(), "reason": reason}


def git(*args):
    return subprocess.check_output(["git", *args], text=True).strip()


def check(tag, allow_patch=False):
    version(tag)
    commit = git("rev-parse", "--verify", f"refs/tags/{tag}^{{commit}}")
    result = decision(tag, git("tag", "--list").splitlines(), allow_patch=allow_patch)
    result["commit"] = commit
    output = os.getenv("GITHUB_OUTPUT")
    if output:
        with open(output, "a", encoding="utf-8") as stream:
            for key, value in result.items():
                stream.write(f"{key}={value}\n")
    print(json.dumps(result, ensure_ascii=False))


def verify(directory, package_version="dev", status="development", commit=None, targets=TARGETS):
    validate(package_version, status)
    directory = Path(directory)
    expected = {archive_name(f"searchExcel_{target}", package_version, status): target for target in targets}
    actual = {path.name for path in directory.glob("*.zip")}
    if actual != set(expected):
        raise ValueError(f"发布附件不完整：缺少 {sorted(set(expected)-actual)}，多出 {sorted(actual-set(expected))}")
    sums = []
    for name in sorted(expected):
        path = directory / name
        target = expected[name]
        prefix = f"searchExcel_{target}/"
        with zipfile.ZipFile(path) as archive:
            bad = archive.testzip()
            if bad:
                raise ValueError(f"程序包校验失败：{name}: {bad}")
            names = set(archive.namelist())
            for entry in names:
                relative = PurePosixPath(entry)
                if not entry.startswith(prefix) or ".." in relative.parts or "\\" in entry:
                    raise ValueError(f"程序包存在异常路径：{name}")
                if any(part in ("files", "local-test", "backups", "test", "tests", "testdata") for part in relative.parts):
                    raise ValueError(f"程序包混入运行或测试数据：{name}")
                if relative.name.startswith("data.db") or relative.name.endswith("_test.go") or relative.suffix.lower() in (".xls", ".xlsx", ".dll", ".c", ".cpp", ".cxx"):
                    raise ValueError(f"程序包混入数据或外部组件：{name}")
            binary = "searchExcel.exe" if target.startswith("windows_") else "searchExcel"
            launcher = "start.bat" if target.startswith("windows_") else "start.command" if target.startswith("darwin_") else "start.sh"
            required = (binary, launcher, "README.md", "BUILD_INFO.json", "docs/RELEASE_NOTES.md",
                        "docs/THIRD_PARTY.md", "docs/xlsimport.md", "licenses/xlsimport/LICENSE", "licenses/xlsimport/LICENSE-APACHE",
                        "licenses/xlsimport/NOTICE", "licenses/go/LICENSE", "licenses/THIRD_PARTY.json")
            if any(prefix + item not in names for item in required):
                raise ValueError(f"程序包缺少必需文件：{name}")
            if target.startswith("windows_"):
                launcher_data = archive.read(prefix + launcher)
                if not launcher_data.isascii() or not launcher_data.endswith(b"\r\n") or b"\n" in launcher_data.replace(b"\r\n", b"") or b"\r" in launcher_data.replace(b"\r\n", b""):
                    raise ValueError(f"Windows 启动器必须使用 ASCII 和 CRLF：{name}")
            if not any(item.startswith(prefix + "licenses/xlsimport/source/") and item.endswith(".go") for item in names):
                raise ValueError(f"程序包缺少移植模块源码：{name}")
            info = json.loads(archive.read(prefix + "BUILD_INFO.json"))
            if (info.get("version"), info.get("status"), info.get("target"), info.get("edition")) != (
                package_version, status, target.replace("_", "/", 1), "standard"
            ):
                raise ValueError(f"程序包版本、状态、平台或类型不一致：{name}")
            if package_version != "dev" and (info.get("source_dirty") is not False or not re.fullmatch(r"[0-9a-f]{40}", info.get("source_commit") or "")):
                raise ValueError(f"发布包未从干净的源码提交构建：{name}")
            if commit and info.get("source_commit") != commit:
                raise ValueError(f"程序包源码提交不匹配：{name}")
            if info.get("binary_sha256") != hashlib.sha256(archive.read(prefix + binary)).hexdigest():
                raise ValueError(f"程序二进制 SHA-256 不匹配：{name}")
            licenses = json.loads(archive.read(prefix + "licenses/THIRD_PARTY.json"))
            if not licenses or any(not module["files"] or any(prefix + "licenses/" + receipt not in names for receipt in module["files"]) for module in licenses):
                raise ValueError(f"程序包第三方许可清单不完整：{name}")
        sums.append(f"{hashlib.sha256(path.read_bytes()).hexdigest()}  {name}")
    (directory / "SHA256SUMS").write_text("\n".join(sums) + "\n", encoding="utf-8")
    print(f"{len(targets)} 个程序包校验完成，已生成 SHA256SUMS")


def notes(tag, previous, output):
    status = "prerelease" if RC.fullmatch(tag) else "stable"
    validate(tag, status)
    if previous:
        validate(previous, "prerelease" if RC.fullmatch(previous) else "stable")
    text = git("show", f"{tag}:docs/RELEASE_NOTES.md")
    label = "预发布" if status == "prerelease" else "正式发布"
    text = re.sub(r"\A# [^\n]+", f"# 搜表 {tag} 发布说明\n\n**{label}**", text, count=1)
    if "免责声明" not in text:
        raise ValueError("目标版本发布说明缺少免责声明")
    history_range = f"{previous}..{tag}" if previous else tag
    history = git("log", "--no-merges", "-30", "--format=- %s (%h)", history_range)
    if history:
        text += "\n\n## 本次提交\n\n" + history
    repository = os.getenv("GITHUB_REPOSITORY", "lushi78778/searchExcel")
    if previous and re.fullmatch(r"[\w.-]+/[\w.-]+", repository):
        text += f"\n\n[查看完整代码差异](https://github.com/{repository}/compare/{previous}...{tag})"
    text += "\n\n程序包从该版本标签构建。请按系统选择 Windows、macOS 或 Linux 的 amd64/arm64 附件，解压后运行启动脚本。\n"
    destination = Path(output)
    destination.parent.mkdir(parents=True, exist_ok=True)
    destination.write_text(text, encoding="utf-8")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    check_parser = commands.add_parser("check")
    check_parser.add_argument("tag")
    check_parser.add_argument("--allow-patch", action="store_true", help="仅在手动发布时允许递增的补丁版本")
    verify_parser = commands.add_parser("verify")
    verify_parser.add_argument("directory")
    verify_parser.add_argument("--version", default="dev")
    verify_parser.add_argument("--status", default="development")
    verify_parser.add_argument("--commit")
    verify_parser.add_argument("--target", choices=TARGETS, action="append")
    notes_parser = commands.add_parser("notes")
    notes_parser.add_argument("tag")
    notes_parser.add_argument("--previous", default="")
    notes_parser.add_argument("--output", required=True)
    args = parser.parse_args()
    if args.command == "check":
        check(args.tag, allow_patch=args.allow_patch)
    elif args.command == "verify":
        verify(args.directory, args.version, args.status, args.commit, args.target or TARGETS)
    else:
        notes(args.tag, args.previous, args.output)


if __name__ == "__main__":
    main()
