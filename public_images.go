package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// A build may be paired with a read-only HTTP cache of public artwork.
// The optional file is verified before parsing. Never add messages,
// addresses, identifiers or newly fetched images to it at runtime.
var publicImagesSHA256 string

type publicImage struct {
	Expires int64  `json:"expires"`
	PNG     []byte `json:"png"`
}
type publicCache map[string]publicImage

var publicImages = sync.OnceValue(func() publicCache {
	if publicImagesSHA256 == "" {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	return verifyCache(readPublicImages(exe), publicImagesSHA256)
})

func readPublicImages(exe string) []byte {
	f, err := os.OpenInRoot(filepath.Dir(exe), "PublicImages.json")
	if err != nil {
		return nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, (256<<10)+1))
	if err != nil || len(data) > 256<<10 {
		return nil
	}
	return data
}

func verifyCache(data []byte, expected string) publicCache {
	digest := sha256.Sum256(data)
	if hex.EncodeToString(digest[:]) != expected {
		return nil
	}
	var entries publicCache
	if json.Unmarshal(data, &entries) != nil {
		return nil
	}
	for address, p := range entries {
		u, err := url.Parse(address)
		if err != nil || !imageAddress(u) || u.RawQuery != "" || u.Fragment != "" || pictureType(p.PNG) != "image/png" {
			return nil
		}
	}
	return entries
}

func (c publicCache) lookup(address string, now int64) []byte {
	if p, ok := c[address]; ok && now < p.Expires {
		return p.PNG
	}
	return nil
}

func cachedPNG(address string) []byte {
	return publicImages().lookup(address, time.Now().Unix())
}
