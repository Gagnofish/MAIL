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
        "**已有用户**　在 MAIL 右上角点“更新” → “检查更新” → “立即更新”。提示更新完成后，关闭所有 MAIL 标签页，再从原收藏打开。已安装 1.10.1 测试版的用户无需重复安装。\n\n"
        "- 从原收藏打开后，邮件在本机网页中显示，方便网页翻译扩展读取标题和正文。请勿收藏临时的 127.0.0.1 地址。\n"
        "- 优化图文邮件的字重、换行和深色模式显示。部分 Google 静态图片和 GitHub 头像因网络或 DNS 加载失败时，MAIL 会尝试通过浏览器的隔离框架加载原图。\n"
        "- 原收藏、扩展权限和 Windows 登录凭据保持不变。专用密码仍在扩展登录页输入，无需开机自启。\n\n"
        "**隐私提示**　请只允许可信扩展访问本机网页。翻译服务可能收到邮件正文。不同插件对本机网页的支持可能不同。"
        f"[查看翻译和隐私说明](https://github.com/Gagnofish/MAIL/blob/{tag}/README.md#网页翻译)\n\n"
        f"**新用户只需下载一个文件**　[MAIL.exe（Intel / AMD）](https://github.com/Gagnofish/MAIL/releases/download/{tag}/MAIL.exe)"
        f" · [MAIL-arm64.exe（ARM64）](https://github.com/Gagnofish/MAIL/releases/download/{tag}/MAIL-arm64.exe)\n\n"
        "1. 双击下载的程序。首次设置会将扩展目录复制到剪贴板，并打开 Edge 扩展页。\n"
        "2. 开启“开发人员模式”，点击“加载解压缩的扩展”。在“文件夹”框按 Ctrl+V，点“选择文件夹”。\n"
        "3. 在扩展登录页或收藏提示页按 Ctrl+D 保存固定入口。以后点这个收藏即可。\n\n"
        "1.6 及更新的收藏夹版也可以等待自动更新。"
        "如果使用 1.5，请关闭 MAIL 标签页，双击新版程序，再在扩展页点一次“重新加载”。\n\n"
        "ZIP 文件供自动更新和源码查阅。程序未经商业代码签名，请核对 SHA256SUMS.txt。\n\n"
        f"[安装步骤与隐私说明](https://github.com/Gagnofish/MAIL/blob/{tag}/README.md)\n")


if __name__ == "__main__":
    main(*sys.argv[1:])
