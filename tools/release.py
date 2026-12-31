"""Build and check MAIL downloads in a fresh Linux checkout, without credentials."""
import hashlib
import json
from pathlib import Path
import re
import struct
import subprocess
import sys
import tempfile
from zipfile import ZIP_DEFLATED, ZipFile


def run(*argv):
    subprocess.run(argv, check=True)


def output(*argv):
    return subprocess.check_output(argv, text=True).strip()


def require(condition, error):
    if not condition:
        raise SystemExit(error)


def main(tag):
    require(re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", tag), "Expected vMAJOR.MINOR.PATCH")
    version = tag[1:]
    manifest = json.loads(Path("edge/manifest.json").read_text())
    require(manifest["version"] == version, "Extension version and tag disagree")
    require(output("git", "rev-parse", "HEAD") == output("git", "rev-parse", f"refs/tags/{tag}^{{commit}}"),
            "HEAD does not match the release tag")
    require(not output("git", "status", "--porcelain"), "Use a clean checkout")
    require(not Path("dist").exists(), "Use a fresh output directory")
    files = output("git", "ls-files", "-z").rstrip("\0").split("\0")
    require(not any(Path(f).name in {"native-host.json", "PublicImages.json", ".env"}
                    or f.lower().endswith((".eml", ".mbox", ".pem", ".key", ".exe", ".syso"))
                    for f in files), "Unexpected local data or binary in the source tree")
    run("go", "mod", "download")
    run("go", "mod", "verify")
    run("go", "test", "-race", "-count=1", "./...")
    run("go", "vet", "./...")
    for script in ("edge/app.js", "edge/open.js"):
        run("node", "--check", script)
    run("go", "run", "github.com/tc-hib/go-winres@v0.3.3", "simply", "--icon", "edge/icon256.png",
        "--arch", "amd64,arm64", "--manifest", "gui", "--product-name", "MAIL", "--file-description",
        "MAIL", "--original-filename", "MAIL.exe", "--file-version", version, "--product-version", version)
    out = Path("dist")
    out.mkdir()
    label = version.removesuffix(".0")
    prefix = f"MAIL-{label}"
    run("git", "archive", "--format=zip", "--prefix=MAIL/", "-o", out / f"{prefix}-Source.zip", "HEAD")
    readme = Path("README.md").read_text().replace("**", "").replace("`", "")
    instructions = readme.replace("\n", "\r\n").encode("utf-8-sig")
    for cpu, arch, machine in (("x64", "amd64", 0x8664), ("arm64", "arm64", 0xaa64)):
        filename = out / f"{prefix}-Windows-{cpu}.zip"
        with tempfile.TemporaryDirectory() as folder:
            exe = Path(folder) / "MAIL.exe"
            env = ("env", "CGO_ENABLED=0", "GOOS=windows", f"GOARCH={arch}")
            run(*env, "go", "vet", "./...")
            run(*env, "go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -H=windowsgui",
                "-o", exe, ".")
            data = exe.read_bytes()
            pe = struct.unpack_from("<I", data, 60)[0]
            require(data[:2] == b"MZ" and data[pe:pe+4] == b"PE\0\0" and
                    struct.unpack_from("<H", data, pe+4)[0] == machine, f"Incorrect Windows target {cpu}")
            with ZipFile(filename, "w", ZIP_DEFLATED, compresslevel=9) as z:
                z.write(exe, "MAIL/MAIL.exe")
                z.writestr("MAIL/使用说明.txt", instructions)
                for f in files:
                    if f in ("设置收藏夹.cmd", "NOTICES.txt") or f.startswith("Edge-AddOn/"):
                        z.write(f, "MAIL/" + f)
                    elif f.startswith("edge/"):
                        z.write(f, "MAIL/Edge-AddOn/" + f)
    require(not output("git", "status", "--porcelain", "--untracked-files=no"), "Build modified source files")
    hashes = []
    for path in sorted(out.glob("*.zip")):
        with ZipFile(path) as z:
            require(z.testzip() is None, "ZIP integrity failure")
            require(b"--setup-favorites" in z.read("MAIL/设置收藏夹.cmd"), "Missing setup launcher")
        hashes.append(f"{hashlib.sha256(path.read_bytes()).hexdigest()}  {path.name}\n")
    (out / "SHA256SUMS.txt").write_text("".join(hashes))
    (out / "RELEASE.md").write_text(
        "适用于 Windows 10 和 11 的 iCloud 邮件客户端。\n\n"
        "Intel 和 AMD 电脑请下载 **x64**，ARM 电脑请下载 **ARM64**。完整解压后运行“设置收藏夹.cmd”。"
        "首次登录请使用 Apple App 专用密码。\n\n"
        "**从 1.5 升级**　关闭所有 MAIL 标签页，直接运行新版“设置收藏夹.cmd”，"
        "在 `edge://extensions` 找到 MAIL，点一次“重新加载”。保留原收藏和登录。\n\n"
        "**从 1.6 起**　收藏夹版默认每天检查 GitHub 正式版，一起更新扩展和本机程序。"
        "在右上角“更新”里也可关闭自动更新、手动检查和安装。\n\n"
        f"[安装步骤与隐私说明](https://github.com/Gagnofish/MAIL/blob/{tag}/README.md)\n")


if __name__ == "__main__":
    main(*sys.argv[1:])
