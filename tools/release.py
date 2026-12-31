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
    standalone = tuple(map(int, version.split("."))) >= (1, 7, 0)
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
            if standalone:
                direct = out / ("MAIL.exe" if cpu == "x64" else "MAIL-arm64.exe")
                direct.write_bytes(data)
            with ZipFile(filename, "w", ZIP_DEFLATED, compresslevel=9) as z:
                z.write(exe, "MAIL/MAIL.exe")
                z.writestr("MAIL/使用说明.txt", instructions)
                for f in files:
                    if f == "NOTICES.txt" or (not standalone and
                            (f == "设置收藏夹.cmd" or f.startswith("Edge-AddOn/"))):
                        z.write(f, "MAIL/" + f)
                    elif f.startswith("edge/"):
                        z.write(f, "MAIL/Edge-AddOn/" + f)
            if standalone:
                with ZipFile(filename) as z:
                    require(z.read("MAIL/MAIL.exe") == direct.read_bytes(), "EXE and updater differ")
                    require(not any(n.endswith(".cmd") for n in z.namelist()), "Unexpected script in update")
    require(not output("git", "status", "--porcelain", "--untracked-files=no"), "Build modified source files")
    hashes = []
    if standalone:
        require(len(list(out.glob("*.exe"))) == 2, "Missing standalone program")
    for path in sorted(out.iterdir()):
        if path.suffix == ".zip":
            with ZipFile(path) as z:
                require(z.testzip() is None, "ZIP integrity failure")
        hashes.append(f"{hashlib.sha256(path.read_bytes()).hexdigest()}  {path.name}\n")
    (out / "SHA256SUMS.txt").write_text("".join(hashes))
    if not standalone:
        return  # Historical draft uploads keep their existing release notes.
    (out / "RELEASE.md").write_text(
        "在 Windows 10 / 11 上直接从 Edge 收藏夹打开 iCloud 邮箱。\n\n"
        "- 在“已发送”里回复会填入原收件人。搜索现在也能匹配收件人和抄送地址。\n"
        "- 发送结果不确定时，再次发送需要确认。断网恢复后不会自动补发。\n"
        "- 刷新期间可以继续切换邮件，每封邮件单独确认已读。移动、归档和移到废纸篓后只更新相关行。\n"
        "- 转发时，原附件由本机程序直接准备，浏览器只接收文件信息和进度。可以提前查看可用的大小估算。\n"
        "- 网络恢复或电脑唤醒后自动尝试同步当前文件夹，保留搜索条件。\n\n"
        "普通邮件仍按 [Apple 的 20 MB 整封上限](https://support.apple.com/zh-cn/102198)核对。"
        f"[查看模拟测试](https://github.com/Gagnofish/MAIL/blob/{tag}/PERFORMANCE.md)\n\n"
        f"**新用户只需下载一个文件**　[MAIL.exe（Intel / AMD）](https://github.com/Gagnofish/MAIL/releases/download/{tag}/MAIL.exe)"
        f" · [MAIL-arm64.exe（ARM64）](https://github.com/Gagnofish/MAIL/releases/download/{tag}/MAIL-arm64.exe)\n\n"
        "1. 双击下载的程序。首次设置会将扩展目录复制到剪贴板，并打开 Edge 扩展页。\n"
        "2. 开启“开发人员模式”，点击“加载解压缩的扩展”。在“文件夹”框按 Ctrl+V，点“选择文件夹”。\n"
        "3. MAIL 打开后按 Ctrl+D 收藏。以后直接点收藏即可，无需开机自启。\n\n"
        "**正在使用 1.6 或更新的收藏夹版**　可以在 MAIL 右上角点“更新”，或等待自动更新。无需重新加载扩展、登录或收藏。"
        "如果使用 1.5，请关闭 MAIL 标签页，双击新版程序，再在扩展页点一次“重新加载”。\n\n"
        "ZIP 文件供自动更新和源码查阅。程序未经商业代码签名，请核对 SHA256SUMS.txt。\n\n"
        f"[安装步骤与隐私说明](https://github.com/Gagnofish/MAIL/blob/{tag}/README.md)\n")


if __name__ == "__main__":
    main(*sys.argv[1:])
