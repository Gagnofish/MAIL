package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// The extension URL derives from the public manifest key and does not
// contain a token, mailbox address, or the port of a portable session.
const favoritesFolder = "MAIL-iCloud"
const favoriteURL = extensionOrigin + "index.html"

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
	if err := root.MkdirAll("extension", 0700); err != nil {
		return "", err
	}
	binary, err := os.ReadFile(exe)
	if err != nil {
		return "", err
	}
	if err = writeSetupFile(root, "MAIL.exe", binary); err != nil {
		return "", err
	}
	if err = writeExtension(root); err != nil {
		return "", err
	}
	// The read-only artwork is optional. Personal mail is never copied.
	if data := readPublicImages(exe); data != nil && verifyCache(data, publicImagesSHA256) != nil {
		if err = writeSetupFile(root, "PublicImages.json", data); err != nil {
			return "", err
		}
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
