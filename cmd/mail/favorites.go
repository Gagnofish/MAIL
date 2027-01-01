package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// The extension URL derives from the public manifest key and does not
// contain a token, mailbox address, or the port of a portable session.
const favoritesFolder = "MAIL-iCloud"
const favoriteURL = extensionOrigin + "index.html"

var errOlderDownload = errors.New("newer version already installed")

func nativeManifest(path string) ([]byte, error) {
	return json.MarshalIndent(map[string]any{
		"name": hostName, "description": "MAIL local iCloud mail reader", "path": path,
		"type": "stdio", "allowed_origins": []string{extensionOrigin},
	}, "", "  ")
}

// Only replace files belonging to MAIL. On repeat setup keep matching
// files intact, especially a helper that Edge might already have open.
func writeSetupFile(root *os.Root, name string, data []byte) error {
	if current, err := root.ReadFile(name); err == nil && bytes.Equal(current, data) {
		return nil
	}
	tmp := name + "." + rand.Text() + ".new"
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return root.Rename(tmp, name)
}

// Stage the signed-in user's helper in a fixed private location. No Edge
// profile files, bookmarks or Windows startup settings are edited.
func installFavoriteFiles(base, exe string) (string, error) {
	if !filepath.IsAbs(base) || !filepath.IsAbs(exe) {
		return "", fmt.Errorf("absolute path required")
	}
	dir := filepath.Join(base, favoritesFolder)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	lock, err := lockUpdate(root)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	// Running a saved download must not roll back a later automatic update.
	if installed, err := root.ReadFile("extension/manifest.json"); err == nil && newer(manifestVersion(installed), mailVersion) {
		return "", errOlderDownload
	}
	if err := root.MkdirAll("extension", 0700); err != nil {
		return "", err
	}
	binary, err := os.ReadFile(exe)
	if err != nil {
		return "", err
	}
	notices, err := assets.ReadFile("NOTICES.txt")
	if err != nil {
		return "", err
	}
	if err = writeSetupFile(root, "NOTICES.txt", notices); err != nil {
		return "", err
	}
	if err = writeSetupFile(root, "MAIL.exe", binary); err != nil {
		return "", err
	}
	if err = writeExtension(root); err != nil {
		return "", err
	}
	manifest, err := nativeManifest(filepath.Join(dir, "MAIL.exe"))
	if err != nil {
		return "", err
	}
	if err = writeSetupFile(root, "native-host.json", manifest); err != nil {
		return "", err
	}
	root.Remove(pendingName)
	return filepath.Join(dir, "native-host.json"), nil
}

func writeExtension(root *os.Root) error {
	entries, err := fs.ReadDir(assets, "edge")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		file, err := assets.ReadFile("edge/" + entry.Name())
		if err != nil {
			return err
		}
		if err = writeSetupFile(root, filepath.Join("extension", entry.Name()), file); err != nil {
			return err
		}
	}
	return nil
}

// Keep the UI preference independent of the vault and update transactions.
// Only two predefined values can be written. No account or search data.
func saveLanguage(dir, value string) error {
	if value != "en" && value != "zh-CN" {
		return os.ErrInvalid
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return writeSetupFile(root, "language", []byte(value))
}

func savedLanguage(dir string) string {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ""
	}
	defer root.Close()
	info, err := root.Lstat("language")
	if err != nil || !info.Mode().IsRegular() || info.Size() > 5 {
		return ""
	}
	data, err := root.ReadFile("language")
	if err == nil && (string(data) == "zh-CN" || string(data) == "en") {
		return string(data)
	}
	return ""
}

func (a *app) interfaceLanguage() string {
	if a.updates != nil && a.updates.dir != "" {
		if value := savedLanguage(a.updates.dir); value != "" {
			return value
		}
	}
	return a.language
}

func firstSetupGuide(path string, copied, opened, chinese bool) (string, string) {
	if !chinese {
		title := "MAIL extension path copied"
		where := "In Edge Extensions, "
		if !opened {
			where = "Open edge://extensions in Edge, then "
		}
		step := "Press Ctrl+V in the Folder field and click Select Folder."
		if !copied {
			title = "Load MAIL in Edge"
			step = "The path couldn’t be copied. Enter this folder path manually.\n\n" + path
		}
		return title, "1. " + where + "enable Developer mode and click Load unpacked.\n\n2. " + step + "\n\n3. When MAIL opens, press Ctrl+D to save it to your favorites."
	}
	title := "已复制 MAIL 扩展目录"
	where := "在 Edge 扩展页"
	if !opened {
		where = "请在 Edge 地址栏输入 edge://extensions 并回车，然后"
	}
	step := "在“文件夹”框按 Ctrl+V，点“选择文件夹”。"
	if !copied {
		title = "请在 Edge 加载 MAIL"
		step = "未能复制目录。请在文件夹选择窗口输入以下路径。\n\n" + path
	}
	return title, "1. " + where + "开启“开发人员模式”，点“加载解压缩的扩展”。\n\n2. " + step + "\n\n3. MAIL 打开后，按 Ctrl+D 保存到收藏夹。"
}
