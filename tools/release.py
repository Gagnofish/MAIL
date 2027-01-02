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


APP = Path("cmd/mail")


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
    manifest = json.loads((APP / "edge/manifest.json").read_text())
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
    run("node", "tools/launch_test.js")
    for script in ("edge/app.js", "edge/open.js"):
        run("node", "--check", APP / script)
    run("go", "-C", APP, "run", "github.com/tc-hib/go-winres@v0.3.3", "simply", "--icon", "edge/icon256.png",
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
                "-o", exe, "./cmd/mail")
            data = exe.read_bytes()
            pe = struct.unpack_from("<I", data, 60)[0]
            require(data[:2] == b"MZ" and data[pe:pe+4] == b"PE\0\0" and
                    struct.unpack_from("<H", data, pe+4)[0] == machine, f"Incorrect Windows target {cpu}")
            direct = out / ("MAIL.exe" if cpu == "x64" else "MAIL-arm64.exe")
            direct.write_bytes(data)
            with ZipFile(filename, "w", ZIP_DEFLATED, compresslevel=9) as z:
                z.write(exe, "MAIL/MAIL.exe")
                z.writestr("MAIL/README.txt", instructions)
                z.write(APP / "NOTICES.txt", "MAIL/NOTICES.txt")
                for f in files:
                    if f.startswith("cmd/mail/edge/"):
                        z.write(f, "MAIL/Edge-AddOn/" + Path(f).relative_to(APP).as_posix())
            with ZipFile(filename) as z:
                require(z.read("MAIL/MAIL.exe") == direct.read_bytes(), "EXE and updater differ")
                require(not any(n.endswith(".cmd") for n in z.namelist()), "Unexpected script in update")
    require(not output("git", "status", "--porcelain", "--untracked-files=no"), "Build modified source files")
    hashes = []
    require(len(list(out.glob("*.exe"))) == 2, "Missing standalone program")
    for path in sorted(out.iterdir()):
        if path.suffix == ".zip":
            with ZipFile(path) as z:
                require(z.testzip() is None, "ZIP integrity failure")
        hashes.append(f"{hashlib.sha256(path.read_bytes()).hexdigest()}  {path.name}\n")
    (out / "SHA256SUMS.txt").write_text("".join(hashes))
    repo = "https://github.com/Gagnofish/MAIL"
    assets = f"{repo}/releases/download/{tag}"
    docs = f"{repo}/blob/{tag}"
    (out / "RELEASE.md").write_text(f"""Open iCloud Mail from a Microsoft Edge favorite on Windows 10 or 11.

**Download one file** · [MAIL.exe for Intel and AMD]({assets}/MAIL.exe) · [MAIL-arm64.exe for Windows on Arm]({assets}/MAIL-arm64.exe) · [SHA-256 checksums]({assets}/SHA256SUMS.txt)

## What changed

- **Faster downloads on uneven connections.** MAIL gives faster readers larger chunks and keeps transferring data while another connection signs in. It can recover once if a connection drops in the middle of a chunk or between chunks.
- **Quicker reading.** The newest message gets priority over nearby previews. A folder count or paperclip arriving during a click no longer causes a second copy of the same message to be fetched. More PDF and archive attachments stay on the server until you need them.
- **Responsive images.** MAIL recognizes more newsletter images and waits to fetch mobile-only artwork until the message fits the smaller layout.
- **Save again.** Click the same attachment again within two minutes to reuse the completed file while its download entry is open. Press **Ctrl+J** in Edge and choose **Show in folder** to find it.

With a simulated slow connection and a delayed second sign-in, an 8 MiB attachment took 2 minutes 26 seconds, down from 6 minutes 41 seconds in 1.16.4. Extra connections cannot raise a shared bandwidth limit. Real iCloud speeds vary.

The update keeps your original favorite and Windows sign-in. It adds no new extension permissions or on-disk mailbox cache.

[View screenshots and setup instructions]({docs}/README.md) · [Read the performance measurements]({docs}/docs/PERFORMANCE.md)

## Update an existing installation

Choose **Updates → Check for Updates → Update Now**. Close all MAIL tabs when installation finishes and reopen your original favorite. Your saved sign-in stays in Windows Credential Manager.

If GitHub is rate-limiting requests or you use version 1.5, close all MAIL tabs and run the new EXE once. Reload the extension if prompted.

## First use

1. Run the EXE. Setup copies the extension folder path to the clipboard and opens the Edge extensions page.
2. Enable **Developer mode**, click **Load unpacked**, paste the path into **Folder** and click **Select Folder**.
3. Press **Ctrl+D** on the MAIL extension page. Sign in with an [Apple app-specific password](https://account.apple.com/).

The executables are unsigned. The ZIP files contain the source and the two update packages.
""")


if __name__ == "__main__":
    main(*sys.argv[1:])
