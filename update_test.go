package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"debug/pe"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const testNext = "33.12.0"

type releaseTransport func(*http.Request) (*http.Response, error)

func (f releaseTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func testPackage(t *testing.T, modify func(string, []byte) []byte) []byte {
	t.Helper()
	var b, exe bytes.Buffer
	exe.WriteString("MZ")
	exe.Write(make([]byte, 58))
	binary.Write(&exe, binary.LittleEndian, uint32(64))
	exe.WriteString("PE\x00\x00")
	machine := map[string]uint16{"amd64": pe.IMAGE_FILE_MACHINE_AMD64, "arm64": pe.IMAGE_FILE_MACHINE_ARM64}[runtime.GOARCH]
	binary.Write(&exe, binary.LittleEndian, pe.FileHeader{Machine: machine, SizeOfOptionalHeader: 240, Characteristics: 2})
	binary.Write(&exe, binary.LittleEndian, pe.OptionalHeader64{Magic: 0x20b, NumberOfRvaAndSizes: 16, Subsystem: 2})
	z := zip.NewWriter(&b)
	add := func(n string, data []byte) {
		if modify != nil {
			data = modify(n, data)
		}
		if data == nil {
			return
		}
		w, e := z.Create(n)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = w.Write(data); e != nil {
			t.Fatal(e)
		}
	}
	add("MAIL/MAIL.exe", exe.Bytes())
	entries, _ := fs.ReadDir(assets, "edge")
	for _, entry := range entries {
		file, _ := assets.ReadFile("edge/" + entry.Name())
		if entry.Name() == "manifest.json" {
			file = bytes.Replace(file, []byte(mailVersion), []byte(testNext), 1)
		}
		if entry.Name() == "app.js" {
			file = []byte("/* next */")
		}
		add("MAIL/Edge-AddOn/edge/"+entry.Name(), file)
	}
	add("../../ignored", []byte("unused"))
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func fakeUpdater(t *testing.T) (*updater, *os.Root) {
	t.Helper()
	base := t.TempDir()
	exe := filepath.Join(base, "MAIL.exe")
	if err := os.WriteFile(exe, []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	manifest, err := installFavoriteFiles(base, exe)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(manifest)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return &updater{dir: dir, exe: filepath.Join(dir, "MAIL.exe")}, root
}

func fakeServer(t *testing.T, mode string) (*http.Client, *int) {
	t.Helper()
	var count int
	bundle := testPackage(t, nil)
	name := "MAIL-33.12-Windows-" + map[string]string{"amd64": "x64", "arm64": "arm64"}[runtime.GOARCH] + ".zip"
	sum := []byte(fmt.Sprintf("%x  %s\n", sha256.Sum256(bundle), name))
	if mode == "mismatch" {
		sum[0] = 'z'
	}
	r := githubRelease{Tag: "v" + testNext, Page: releasesURL + "tag/v" + testNext}
	files := map[string][]byte{}
	for n, data := range map[string][]byte{name: bundle, "SHA256SUMS.txt": sum} {
		url := releasesURL + "download/v" + testNext + "/" + n
		a := githubAsset{Name: n, URL: url, Size: int64(len(data)), Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(data)), State: "uploaded"}
		a.Uploader.ID = actionsBot
		switch mode {
		case "other":
			a.Uploader.ID = 1
		case "url":
			a.URL = "https://invalid.example/test"
		case "large":
			a.Size = maxDownload + 1
		case "duplicate":
			r.Assets = append(r.Assets, a)
		case "draft":
			r.Draft = true
		case "prerelease":
			r.Prerelease = true
		case "downgrade":
			r.Tag = "v1.0.0"
			r.Page = releasesURL + "tag/v1.0.0"
		}
		files[url] = data
		r.Assets = append(r.Assets, a)
	}
	if mode == "corrupt" {
		bundle[2] ^= 1
	}
	files[latestURL], _ = json.Marshal(r)
	return &http.Client{Transport: releaseTransport(func(req *http.Request) (*http.Response, error) {
		count++
		b, ok := files[req.URL.String()]
		if !ok || req.Method != "GET" || req.Body != nil || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
			t.Fatal("unexpected request")
		}
		if mode == "offline" {
			return nil, io.ErrUnexpectedEOF
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(b)), ContentLength: int64(len(b))}, nil
	})}, &count
}

func TestUpdateLifecycle(t *testing.T) {
	for _, manual := range []bool{false, true} {
		u, root := fakeUpdater(t)
		c, count := fakeServer(t, "")
		u.client = c
		run := func(op string) *updateStatus { return u.run(context.Background(), op) }
		op := "updateAuto"
		if manual {
			if run("updateOff").Auto || run("updateAuto").Auto || *count != 0 {
				t.Fatal("disabled still checks")
			}
			if s := run("updateCheck"); s.State != "available" || s.Checked == 0 || *count != 1 || !u.isCurrent(root) {
				t.Fatalf("manual check %+v", s)
			}
			op = "updateInstall"
		}
		if s := run(op); s.State != "ready" || s.Latest != testNext || s.Auto == manual {
			t.Fatalf("install %+v", s)
		}
		if u.isCurrent(root) || run("updateAuto").State != "ready" {
			t.Fatal("old tab updated twice")
		}
		for file, want := range map[string]string{"MAIL.exe": "previous", "extension/app.js": "/* next */"} {
			if b, err := root.ReadFile(file); err != nil || string(b) != want {
				t.Fatal(file, err)
			}
		}
		next := &updater{dir: u.dir, exe: filepath.Join(u.dir, "MAIL-"+testNext+".exe")}
		if !next.isCurrent(root) {
			t.Fatal("helper switch failed")
		}
		if _, err := os.Stat(next.exe); err != nil {
			t.Fatal(err)
		}
		if _, err := root.Stat(pendingName); !os.IsNotExist(err) {
			t.Fatal("incomplete update")
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(u.dir), "ignored")); !os.IsNotExist(err) {
			t.Fatal("unexpected file")
		}
	}
}

func TestUpdateRejects(t *testing.T) {
	for _, mode := range []string{"other", "url", "large", "duplicate", "draft", "prerelease", "corrupt", "mismatch", "offline", "downgrade"} {
		t.Run(mode, func(t *testing.T) {
			u, root := fakeUpdater(t)
			c, count := fakeServer(t, mode)
			u.client = c
			want := "invalid"
			if mode == "offline" {
				want = "network"
			}
			if mode == "downgrade" {
				want = "current"
			}
			if s := u.run(context.Background(), "updateAuto"); s.State != want || !u.isCurrent(root) {
				t.Fatalf("%+v", s)
			}
			n := *count
			u.run(context.Background(), "updateAuto")
			if n != *count {
				t.Fatal("duplicate automatic checks")
			}
			if n > 1 && mode != "mismatch" && mode != "corrupt" {
				t.Fatal("unnecessary download")
			}
		})
	}
}

func TestUpdateRollbackAndLock(t *testing.T) {
	u, root := fakeUpdater(t)
	lock, err := lockUpdate(root)
	if err != nil {
		t.Fatal(err)
	}
	if u.run(context.Background(), "updateAuto").State != "busy" {
		t.Fatal("missing process lock")
	}
	lock.Close()
	files, err := unpackRelease(testPackage(t, nil), testNext)
	if err != nil {
		t.Fatal(err)
	}
	// A late write fails after app.js was already replaced.
	files["extension/zzz/missing"] = []byte("fail")
	if u.apply(root, testNext, files) == nil {
		t.Fatal("expected failure")
	}
	verify := func() {
		prev, _ := assets.ReadFile("edge/app.js")
		app, _ := root.ReadFile("extension/app.js")
		if !u.isCurrent(root) || !bytes.Equal(prev, app) {
			t.Fatal("rollback failed")
		}
	}
	verify()
	if writeSetupFile(root, pendingName, []byte(mailVersion)) != nil || writeSetupFile(root, "extension/app.js", []byte("interrupted")) != nil {
		t.Fatal("fixture")
	}
	u.run(context.Background(), "updateStatus")
	verify()
}

func TestReleaseValidation(t *testing.T) {
	for _, v := range []string{"0.0.0", "1.2", "v1.2.3", "1.02.3", "2.0.0-beta", "1.3.4/../file", "1.1.65536"} {
		if _, ok := versionParts(v); ok {
			t.Fatal(v)
		}
	}
	if !newer("1.10.0", "1.9.9") || newer("2.1.0", "2.1.0") || newer("2.3.4", "3.0.0") {
		t.Fatal("order")
	}
	for _, file := range []string{"open.js", "MAIL.exe", "manifest.json"} {
		b := testPackage(t, func(n string, data []byte) []byte {
			if !strings.HasSuffix(n, file) {
				return data
			}
			switch file {
			case "open.js":
				return nil
			case "MAIL.exe":
				return []byte("not a PE")
			default:
				return bytes.Replace(data, []byte("nativeMessaging"), []byte("tabs"), 1)
			}
		})
		if _, err := unpackRelease(b, testNext); err == nil {
			t.Fatal(file)
		}
	}
	origin, _ := http.NewRequest("GET", releasesURL, nil)
	for _, url := range []string{"https://github.com.example.org/a", "http://release-assets.githubusercontent.com/", "https://user@objects.githubusercontent.com/", "https://127.0.0.1/"} {
		req, _ := http.NewRequest("GET", url, nil)
		if updateHTTP.CheckRedirect(req, []*http.Request{origin}) == nil {
			t.Fatal(url)
		}
	}
}

func TestUpdateDoesNotUseVault(t *testing.T) {
	a := &app{}
	body := a.dispatch(context.Background(), []byte(`{"op":"updateStatus"}`))
	if !bytes.Contains(body, []byte(`"managed":false`)) {
		t.Fatal(string(body))
	}
}
