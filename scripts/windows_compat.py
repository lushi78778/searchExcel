#!/usr/bin/env python3
"""从官方 Go SDK 和固定源码补丁构建 Windows 7/10 共用的试用包。"""

import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import platform
import shutil
import struct
import subprocess
import tarfile
import tempfile
import urllib.request
import zipfile

from build_info import RC, archive_name, metadata, source_identity

ROOT = Path(__file__).resolve().parents[1]
VENDOR = ROOT / "third_party/go-win7"
PACKAGES = ("searchExcel_windows_amd64_win7_preview.zip", "searchExcel_windows_check.zip")


def digest(path):
    checksum = hashlib.sha256()
    with Path(path).open("rb") as stream:
        for block in iter(lambda: stream.read(1 << 20), b""):
            checksum.update(block)
    return checksum.hexdigest()


def specification():
    config = json.loads((VENDOR / "toolchain.json").read_text(encoding="utf-8"))
    for patch in config["patches"]:
        if digest(VENDOR / patch["file"]) != patch["sha256"]:
            raise ValueError("兼容补丁校验失败：" + patch["file"])
    return config


def prepare_sdk(cache):
    config = specification()
    machine = {"aarch64": "arm64", "x86_64": "amd64"}.get(platform.machine(), platform.machine())
    host = platform.system().lower() + "/" + machine
    if host not in config["archives"]:
        raise ValueError("当前构建主机暂不支持，请使用 Linux amd64 或 macOS arm64；目标程序仍为 Windows amd64")
    identity = hashlib.sha256((VENDOR / "toolchain.json").read_bytes()).hexdigest()
    sdk = cache / (config["version"] + "-win7-" + identity[:12])
    marker = sdk / "searchExcel-toolchain.json"
    if marker.exists():
        receipt = json.loads(marker.read_text(encoding="utf-8"))
        if receipt["specification_sha256"] != identity or any(digest(sdk / p) != h for p, h in receipt["files"].items()):
            raise ValueError("缓存的兼容 SDK 已改变，请删除该缓存目录后重建：" + str(sdk))
        return sdk, receipt
    cache.mkdir(parents=True, exist_ok=True)
    archive_info = config["archives"][host]
    archive = cache / archive_info["filename"]
    if not archive.exists() or digest(archive) != archive_info["sha256"]:
        partial = archive.with_suffix(".partial")
        print("下载官方 SDK：" + archive.name, flush=True)
        try:
            with urllib.request.urlopen("https://dl.google.com/go/" + archive.name, timeout=60) as response, partial.open("wb") as stream:
                shutil.copyfileobj(response, stream)
            if digest(partial) != archive_info["sha256"]:
                raise ValueError("官方 SDK SHA-256 校验失败")
            partial.replace(archive)
        finally:
            partial.unlink(missing_ok=True)
    with tempfile.TemporaryDirectory(prefix="sdk-", dir=cache) as temporary:
        with tarfile.open(archive) as source:
            for member in source.getmembers():
                path = PurePosixPath(member.name)
                if path.is_absolute() or ".." in path.parts or path.parts[0] != "go" or not (member.isfile() or member.isdir()):
                    raise ValueError("官方 SDK 压缩包包含异常路径")
            source.extractall(temporary)
        staging = Path(temporary) / "go"
        patched = set()
        for patch in config["patches"]:
            data = (VENDOR / patch["file"]).read_text(encoding="utf-8")
            patched.update(line[6:] for line in data.splitlines() if line.startswith("+++ b/"))
            subprocess.run(["patch", "--batch", "-F", "0", "-p1", "-i", str(VENDOR / patch["file"])], cwd=staging, check=True)
        # 工具程序保持官方原样；标准库与运行时源码由官方编译器重新交叉编译。
        files = sorted(patched | {"bin/go", "pkg/tool/" + host.replace("/", "_") + "/compile", "pkg/tool/" + host.replace("/", "_") + "/link"})
        receipt = {"version": config["version"], "revision": config["revision"], "specification_sha256": identity,
                   "archive": archive_info, "files": {p: digest(staging / p) for p in files}}
        (staging / marker.name).write_text(json.dumps(receipt, indent=2) + "\n", encoding="utf-8")
        if sdk.exists():
            raise ValueError("SDK 目录已存在但没有有效构建记录：" + str(sdk))
        staging.rename(sdk)
    return sdk, receipt


def zip_tree(root, output):
    with zipfile.ZipFile(output, "w", zipfile.ZIP_DEFLATED, compresslevel=9) as archive:
        for path in sorted(root.rglob("*")):
            if path.is_file():
                archive.write(path, Path(root.name) / path.relative_to(root))


def inspect_binary(path):
    """核对 PE 架构、最低子系统版本和静态导入；此检查不代替旧系统运行。"""
    data = Path(path).read_bytes()
    pe = struct.unpack_from("<I", data, 0x3C)[0]
    if data[:2] != b"MZ" or data[pe:pe + 4] != b"PE\0\0" or struct.unpack_from("<H", data, pe + 4)[0] != 0x8664:
        raise ValueError("兼容构建不是 Windows amd64 PE 程序")
    optional = pe + 24
    if struct.unpack_from("<H", data, optional)[0] != 0x20B:
        raise ValueError("兼容构建不是 PE32+ 程序")
    subsystem = struct.unpack_from("<HH", data, optional + 48)
    if subsystem > (6, 1):
        raise ValueError("PE 最低子系统版本高于 Windows 7")
    section_start = optional + struct.unpack_from("<H", data, pe + 20)[0]
    sections = [struct.unpack_from("<IIII", data, section_start + 40 * i + 8)
                for i in range(struct.unpack_from("<H", data, pe + 6)[0])]

    def offset(rva):
        for virtual_size, address, raw_size, position in sections:
            if address <= rva < address + min(virtual_size, raw_size):
                return position + rva - address
        raise ValueError("PE 导入表指向无效文件位置")

    def string(position):
        return data[position:data.index(b"\0", position)].decode("ascii")

    imports = {}
    position = offset(struct.unpack_from("<I", data, optional + 120)[0])
    while any(data[position:position + 20]):
        original, _, _, name, first = struct.unpack_from("<IIIII", data, position)
        dll = string(offset(name)).lower()
        if dll != "kernel32.dll":
            raise ValueError("兼容构建出现预期之外的静态 DLL 依赖：" + dll)
        table = offset(original or first)
        functions = []
        while True:
            thunk = struct.unpack_from("<Q", data, table)[0]
            if not thunk:
                break
            if thunk >> 63:
                raise ValueError("兼容构建出现未审查的序号导入")
            functions.append(string(offset(thunk) + 2))
            table += 8
        if "LoadLibraryExW" in functions or "LoadLibraryExA" in functions:
            raise ValueError("旧系统 DLL 加载回退补丁未生效")
        imports[dll] = functions
        position += 20
    return {"machine": "amd64", "subsystem_version": list(subsystem), "static_imports": imports}


def copy_runtime_materials(package):
    """随包文档与许可独立整理，正式程序不携带测试源码和样本。"""
    for relative in ["README.md", *[str(p.relative_to(ROOT)) for p in (ROOT / "docs").glob("*.md")]]:
        text = (ROOT / relative).read_text(encoding="utf-8").replace("third_party/xlsimport/", "licenses/xlsimport/")
        if relative == "README.md":
            text = "> **Windows 7/10 64 位兼容试用包：实际验证范围见 docs/WINDOWS_COMPAT.md。**\n\n" + text
            for name in ("configs/config.example.yaml", "docker-compose.yml"):
                text = text.replace("](" + name + ")", "](https://github.com/lushi78778/searchExcel/blob/master/" + name + ")")
        destination = package / relative
        destination.parent.mkdir(parents=True, exist_ok=True)
        destination.write_text(text, encoding="utf-8")
    shutil.copyfile(ROOT / "scripts/start.bat", package / "start.bat")
    for name in ("LICENSE", "LICENSE-APACHE", "NOTICE"):
        target = package / "licenses/xlsimport" / name
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(ROOT / "third_party/xlsimport" / name, target)
    for source in (ROOT / "src/xlsimport").glob("*.go"):
        if source.name.endswith("_test.go"):
            continue
        target = package / "licenses/xlsimport/source" / source.name
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(source, target)
    for source in VENDOR.iterdir():
        target = package / "licenses/go-win7" / source.name
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(source, target)


def write_checksums(output, packages=PACKAGES):
    """只记录本次构建约定的附件，拒绝混入旧版本压缩包。"""
    actual = {p.name for p in output.glob("*.zip")}
    if actual != set(packages):
        raise ValueError("预发布附件清单不一致：" + str(sorted(actual ^ set(packages))))
    sums = [f"{digest(output / name)}  {name}" for name in packages]
    (output / "SHA256SUMS").write_text("\n".join(sums) + "\n", encoding="utf-8")


def build(cache, output, version="dev"):
    status = "prerelease" if RC.fullmatch(version) else "preview"
    source_identity(ROOT, version, status)
    packages = tuple(archive_name(Path(name).stem, version, status) for name in PACKAGES)
    sdk, receipt = prepare_sdk(cache)
    output.mkdir(parents=True, exist_ok=True)
    env = dict(os.environ, GOROOT=str(sdk), GOTOOLCHAIN="local", CGO_ENABLED="0", GOOS="windows", GOARCH="amd64", GOAMD64="v1", GOFLAGS="", GOWORK="off")
    env["GOCACHE"] = str(cache / "build-cache")
    go = str(sdk / "bin/go")
    host_env = {key: value for key, value in env.items() if key not in {"GOOS", "GOARCH", "GOAMD64"}}
    flags = f"-w -s -X main.buildVersion={version} -X main.releaseStatus={status}"
    with tempfile.TemporaryDirectory(prefix="windows-package-", dir=cache) as temporary:
        package = Path(temporary) / "searchExcel_windows_amd64"
        package.mkdir()
        binary = package / "searchExcel.exe"
        subprocess.run([go, "build", "-trimpath", "-ldflags=" + flags, "-o", str(binary), "./src/cmd/server"], cwd=ROOT, env=env, check=True)
        pe_info = inspect_binary(binary)
        binary_settings = subprocess.check_output([go, "version", "-m", str(binary)], cwd=ROOT, env=env, text=True)
        if "CGO_ENABLED=0" not in binary_settings or "GOAMD64=v1" not in binary_settings:
            raise ValueError("程序内记录的 CGO 或 CPU 构建选项不符合预期")
        copy_runtime_materials(package)
        subprocess.run([go, "run", "./scripts/licensebundle", "-go", go, "-binary", str(binary),
                        "-output", str(package / "licenses")], cwd=ROOT, env=host_env, check=True)
        build_info = metadata(ROOT, version, status, "windows/amd64", "win7-preview", binary)
        build_info.update(toolchain=receipt, GOAMD64="v1", CGO_ENABLED="0", pe=pe_info, binary_build_settings=binary_settings)
        (package / "BUILD_INFO.json").write_text(json.dumps(build_info, indent=2) + "\n", encoding="utf-8")
        zip_tree(package, output / packages[0])
        # 验证工具单独交付，不增加正式程序包体积，不读取用户 Excel。
        checker = Path(temporary) / "searchExcel_windows_check"
        checker.mkdir()
        fixture = "".join((ROOT / "test/testdata/xls/compat.b64").read_text(encoding="utf-8").split())
        subprocess.run([go, "build", "-trimpath", "-ldflags=" + flags + " -X main.fixtureBase64=" + fixture,
                        "-o", str(checker / "searchExcel-check.exe"), "./test/compat/windowscheck"], cwd=ROOT, env=env, check=True)
        check_binary = checker / "searchExcel-check.exe"
        checker_pe = inspect_binary(check_binary)
        shutil.copyfile(ROOT / "test/compat/check.bat", checker / "check.bat")
        shutil.copyfile(ROOT / "docs/WINDOWS_COMPAT.md", checker / "README.md")
        shutil.copytree(VENDOR, checker / "licenses/go-win7")
        subprocess.run([go, "run", "./scripts/licensebundle", "-go", go, "-binary", str(check_binary),
                        "-output", str(checker / "licenses")], cwd=ROOT, env=host_env, check=True)
        checker_info = metadata(ROOT, version, status, "windows/amd64", "win7-checker", check_binary)
        checker_info.update(toolchain=receipt, GOAMD64="v1", CGO_ENABLED="0", pe=checker_pe)
        (checker / "BUILD_INFO.json").write_text(json.dumps(checker_info, indent=2) + "\n", encoding="utf-8")
        zip_tree(checker, output / packages[1])
    write_checksums(output, packages)
    print("兼容试用包与独立验证工具已生成：" + str(output), flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--cache", type=Path, default=Path(tempfile.gettempdir()) / "searchExcel-win7-sdk")
    parser.add_argument("--output", type=Path, default=Path(tempfile.gettempdir()) / "searchExcel-win7-preview")
    parser.add_argument("--version", default="dev", help="要构建的 Git 标签；本地试用可使用 dev")
    args = parser.parse_args()
    build(args.cache.resolve(), args.output.resolve(), args.version)


if __name__ == "__main__":
    main()
