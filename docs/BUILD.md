# Building MAIL

[MAIL](../README.md) is a Windows application with an embedded Microsoft Edge extension. The Go process connects to iCloud. Edge opens the interface and starts the process through Native Messaging. Building and testing require no Apple credentials.

## Windows build

Use the Go version in [go.mod](../go.mod), Git and PowerShell. Run these commands in a clean checkout. Use `arm64` in place of `amd64` for Windows on Arm.

```powershell
go mod download
go mod verify
go test ./...
go vet ./...

$version = (Get-Content cmd/mail/edge/manifest.json -Raw | ConvertFrom-Json).version
go -C cmd/mail run github.com/tc-hib/go-winres@v0.3.3 simply --icon edge/icon256.png --arch amd64,arm64 --manifest gui --product-name MAIL --file-description MAIL --original-filename MAIL.exe --file-version $version --product-version $version
$env:CGO_ENABLED = '0'
$env:GOOS = 'windows'
$env:GOARCH = 'amd64'
go build -trimpath -buildvcs=false -ldflags="-s -w -H=windowsgui" -o MAIL.exe ./cmd/mail
```

The EXE embeds the files from [edge](../cmd/mail/edge). The resource generator adds the Windows icon, manifest and file version. Running the EXE sets up the favorite workflow for the current user. Use a separate Windows user to test installations without disturbing an existing copy. For a temporary local page, run `MAIL.exe --portable`.

## Source map

| Area | Entry points |
| --- | --- |
| Setup and credentials | [main_windows.go](../cmd/mail/main_windows.go), [favorites.go](../cmd/mail/favorites.go), [clipboard_windows.go](../cmd/mail/clipboard_windows.go) |
| Extension and local reader | [open.js](../cmd/mail/edge/open.js), [transport.go](../cmd/mail/transport.go), [web.go](../cmd/mail/web.go), [app.js](../cmd/mail/edge/app.js) |
| Inbox and mailboxes | [startup.go](../cmd/mail/startup.go), [polling.go](../cmd/mail/polling.go), [mail.go](../cmd/mail/mail.go), [folders.go](../cmd/mail/folders.go) |
| Message selection and MIME | [priority.go](../cmd/mail/priority.go), [reading.go](../cmd/mail/reading.go), [sections.go](../cmd/mail/sections.go), [parse.go](../cmd/mail/parse.go) |
| HTML, CSS and images | [render.go](../cmd/mail/render.go), [render_css.go](../cmd/mail/render_css.go), [pictures.go](../cmd/mail/pictures.go) |
| Compose, send and download | [formatting.go](../cmd/mail/formatting.go), [send.go](../cmd/mail/send.go), [upload.go](../cmd/mail/upload.go), [download.go](../cmd/mail/download.go), [stream.go](../cmd/mail/stream.go), [ranges.go](../cmd/mail/ranges.go) |
| Distribution | [release.go](../cmd/mail/release.go), [update.go](../cmd/mail/update.go), [release.py](../tools/release.py) |

**Compatibility.** Existing updaters check the extension file list and manifest against the installed version. Keep the public key, allowed origin, permissions, filenames and default action metadata stable. The worker localizes the action title at runtime. English labels and the Simplified Chinese dictionary share the existing script so older installations can accept the update. The language selector must never translate sender content or change addresses.

## Local checks

Run the following from the repository root on Linux with Go, a C compiler for the race detector, Node.js and Python 3. Browser tests use Playwright, Pillow, a `chromium` executable on `PATH`, and a font with Simplified Chinese glyphs. Install the Python packages with `python3 -m pip install playwright Pillow` in a virtual environment outside the checkout.

```bash
set -e
go mod verify
go test -race -count=1 ./...
go vet ./...
for arch in amd64 arm64; do
  GOOS=windows GOARCH="$arch" CGO_ENABLED=0 go vet ./...
done
node --check cmd/mail/edge/app.js
node --check cmd/mail/edge/open.js
node --check tools/check-reader.cjs
node tools/launch_test.js
for test in tools/*_test.py; do
  case "$test" in
    tools/startup_test.py) continue ;;
  esac
  python3 -B "$test"
done
```

The browser suite uses generated messages and intercepted local requests. It covers language switching, draft editing, searches, selection, mailbox changes, last-click priority, attachment handling, translation, responsive artwork, theme changes and background colors. The [download tests](../tools/download_test.py) cover cancellation, waiting, retries, saving again and clearing files at sign-out in both languages. [Stream tests](../cmd/mail/stream_test.go) cover interruption, connection reuse, changed accounts and folders, and incomplete server responses. [Parallel download tests](../cmd/mail/ranges_test.go) check reader limits, custom mailboxes, out-of-order data, interrupted sockets, refused logins and invalid responses. The [timing tests](PERFORMANCE.md) require separate instrumented binaries.

The [Windows smoke test](../tools/check-first-run.ps1) is restricted to a disposable GitHub-hosted Windows account. It installs MAIL, checks the clipboard and native host, and runs Edge with a synthetic mailbox and a test translation extension. It checks that Edge receives the expected file name and every byte of an 8 MiB sample attachment. It does not sign in to iCloud or deliver mail.

## Release builds

Update the version in the extension manifest and third-party notices, the download links in the README, and the release notes generated by [tools/release.py](../tools/release.py). Run the tests before tagging. Use a fresh Linux checkout at the exact stable tag for a local packaging check.

```bash
tag="v$(node -p 'require("./cmd/mail/edge/manifest.json").version')"
python3 tools/release.py "$tag"
(cd dist && sha256sum --check --strict SHA256SUMS.txt)
```

The script verifies the tag and working tree, runs tests, cross-compiles both Windows targets and checks the PE headers and ZIP contents. Each standalone EXE must be identical to the program inside its matching update ZIP. The source archive is made from the tagged tree.

The [release workflow](../.github/workflows/release.yml) tests first launch on pushes to `main`. Creating a stable version tag in the upstream repository builds the downloads, tests setup and update handling on Windows, checks the hashes and publishes a GitHub release. A manual run targets an existing empty draft. The workflow publishes unsigned executables. Its checksums verify file integrity within the same GitHub trust boundary.
