package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFavoriteIdentity(t *testing.T) {
	manifest, err := assets.ReadFile("edge/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Key         []byte
		Permissions []string
	}
	if err := json.Unmarshal(manifest, &config); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(config.Key)
	var id []byte
	for _, v := range hash[:16] {
		id = append(id, 'a'+(v>>4), 'a'+(v&15))
	}
	if "chrome-extension://"+string(id)+"/" != extensionOrigin || favoriteURL != "chrome-extension://agcnhjkkojeofegngaamdoppigaopkae/index.html" {
		t.Fatal("extension no longer matches the host or existing bookmarks")
	}
	if len(config.Permissions) != 1 || config.Permissions[0] != "nativeMessaging" {
		t.Fatalf("unexpected permissions %v", config.Permissions)
	}
}

func TestFavoriteSetup(t *testing.T) {
	base := filepath.Join(t.TempDir(), "用户 Mail")
	download := t.TempDir()
	exe := filepath.Join(download, "MAIL.exe")
	if err := os.WriteFile(filepath.Join(download, "PublicImages.json"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, favoritesFolder)
	installed := filepath.Join(dir, "MAIL.exe")
	entries, err := fs.ReadDir(assets, "edge")
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"v1", "v1", "v2"} {
		if err := os.WriteFile(exe, []byte(version), 0600); err != nil {
			t.Fatal(err)
		}
		path, err := installFavoriteFiles(base, exe)
		if err != nil {
			t.Fatal(err)
		}
		if path != filepath.Join(dir, "native-host.json") {
			t.Fatal(path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var host struct {
			Name, Path, Type string
			Allowed          []string `json:"allowed_origins"`
		}
		if err := json.Unmarshal(data, &host); err != nil {
			t.Fatal(err)
		}
		if host.Path != installed || host.Name != hostName || host.Type != "stdio" || len(host.Allowed) != 1 || host.Allowed[0] != extensionOrigin {
			t.Fatalf("host %s", data)
		}
		if err := os.Remove(exe); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(host.Path); err != nil || string(data) != version {
			t.Fatalf("helper unavailable after removing download: %v", err)
		}
		for _, entry := range entries {
			name := entry.Name()
			want, err := assets.ReadFile("edge/" + name)
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(dir, "extension", name))
			if err != nil || !bytes.Equal(want, got) {
				t.Errorf("unexpected installed resource %s (%v)", name, err)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "PublicImages.json")); !os.IsNotExist(err) {
			t.Fatal("unexpected public image cache")
		}
	}
	if _, err := installFavoriteFiles("relative", exe); err == nil {
		t.Fatal("relative path accepted")
	}
}

func TestInterfaceLanguage(t *testing.T) {
	dir := t.TempDir()
	u := &updater{dir: dir}
	open := func() *app { return &app{vault: &testVault{}, updates: u} }
	state := func() string { return open().handle(t.Context(), request{Op: "state"}).Language }
	if state() != "" {
		t.Fatal("unexpected saved preference")
	}
	for _, lang := range []string{"zh-CN", "en"} {
		r := open().handle(t.Context(), request{Op: "language", Language: lang})
		if r.Language != lang || state() != lang {
			t.Fatal("preference not retained")
		}
	}
	if r := open().handle(t.Context(), request{Op: "language", Language: "unknown"}); r.Error != "input" || state() != "en" {
		t.Fatal("invalid preference written")
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 1 || files[0].Name() != "language" {
		t.Fatal("unexpected preferences", files)
	}
}

func TestFavoriteGuide(t *testing.T) {
	dir := `C:\Users\本机 用户\AppData\Local\MAIL-iCloud\extension`
	for _, copied := range []bool{true, false} {
		for _, opened := range []bool{true, false} {
			title, body := firstSetupGuide(dir, copied, opened, false)
			if strings.Contains(title, "copied") != copied || strings.Contains(body, "Ctrl+V") != copied ||
				strings.Contains(body, dir) == copied || strings.Contains(body, "edge://extensions") == opened ||
				!strings.Contains(body, "Ctrl+D") || !strings.Contains(body, "Load unpacked") {
				t.Fatal("unexpected English setup guide", title, body)
			}
			title, body = firstSetupGuide(dir, copied, opened, true)
			if strings.Contains(title, "已复制") != copied ||
				strings.Contains(body, "Ctrl+V") != copied ||
				strings.Contains(body, dir) == copied ||
				strings.Contains(body, "edge://extensions") == opened ||
				!strings.Contains(body, "Ctrl+D") || !strings.Contains(body, "加载解压缩的扩展") {
				t.Fatalf("unexpected setup guide: %s %s", title, body)
			}
		}
	}
}

func TestFavoritePreservesNewerVersion(t *testing.T) {
	base := t.TempDir()
	exe := filepath.Join(base, "MAIL.exe")
	if err := os.WriteFile(exe, []byte("current"), 0600); err != nil {
		t.Fatal(err)
	}
	path, err := installFavoriteFiles(base, exe)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	manifest := filepath.Join(dir, "extension", "manifest.json")
	if err := os.WriteFile(manifest, []byte(`{"version":"65.0.1"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("older"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = installFavoriteFiles(base, exe); !errors.Is(err, errOlderDownload) {
		t.Fatal(err)
	}
	if binary, err := os.ReadFile(filepath.Join(dir, "MAIL.exe")); err != nil || string(binary) != "current" {
		t.Fatal("existing binary changed")
	}
	if m, err := os.ReadFile(manifest); err != nil || manifestVersion(m) != "65.0.1" {
		t.Fatal("existing extension changed")
	}
}
