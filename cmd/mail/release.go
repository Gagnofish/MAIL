package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"debug/pe"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	latestURL   = "https://api.github.com/repositories/1518874974/releases/latest"
	releasesURL = "https://github.com/Gagnofish/MAIL/releases/"
	actionsBot  = 41898282
	maxDownload = 48 << 20
)

var errUntrusted = errors.New("invalid MAIL release")

type releaseLimit struct{ retryAt int64 }

func (e *releaseLimit) Error() string { return "GitHub release check rate limited" }

// GitHub can answer with either 403 or 429. Never forward the response
// body (which may include the user's IP address) to the page or settings.
func checkReleaseLimit(r *http.Response, now int64) *releaseLimit {
	if r.StatusCode != http.StatusForbidden && r.StatusCode != http.StatusTooManyRequests {
		return nil
	}
	remaining := r.Header.Get("X-RateLimit-Remaining")
	retry := r.Header.Get("Retry-After")
	if r.StatusCode == http.StatusForbidden && remaining != "0" && retry == "" {
		data, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		var result struct{ Message string }
		if json.Unmarshal(data, &result) != nil || !strings.Contains(strings.ToLower(result.Message), "rate limit") {
			return nil
		}
	}
	var until int64
	if remaining == "0" {
		until, _ = strconv.ParseInt(r.Header.Get("X-RateLimit-Reset"), 10, 64)
	}
	if seconds, err := strconv.ParseInt(retry, 10, 32); err == nil && seconds > 0 {
		until = max(until, now+seconds)
	} else if t, err := http.ParseTime(retry); err == nil {
		until = max(until, t.Unix())
	}
	if until <= now || until > now+86400 {
		until = 0
	}
	return &releaseLimit{retryAt: until}
}

var updateHTTP = &http.Client{
	Timeout: 90 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 4 || req.URL.Scheme != "https" || req.URL.User != nil {
			return errUntrusted
		}
		switch req.URL.Host {
		case "release-assets.githubusercontent.com", "objects.githubusercontent.com":
			if len(via) > 0 && via[0].URL.Host == "github.com" {
				return nil
			}
		}
		return errUntrusted
	},
}

type githubAsset struct {
	Name, Digest, State string
	Size                int64
	URL                 string `json:"browser_download_url"`
	Uploader            struct{ ID int64 }
}
type githubRelease struct {
	Tag               string `json:"tag_name"`
	Page              string `json:"html_url"`
	Draft, Prerelease bool
	Assets            []githubAsset
}
type packageInfo struct {
	version      string
	bundle, sums githubAsset
}

func versionParts(v string) ([3]int, bool) {
	var result [3]int
	pieces := strings.Split(v, ".")
	if len(pieces) != 3 {
		return result, false
	}
	for i, s := range pieces {
		n, err := strconv.ParseUint(s, 10, 16)
		if err != nil || strconv.FormatUint(n, 10) != s {
			return result, false
		}
		result[i] = int(n)
	}
	return result, result != [3]int{}
}
func newer(v, current string) bool {
	a, ok := versionParts(v)
	b, valid := versionParts(current)
	if !ok || !valid {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}

func manifestVersion(data []byte) string {
	var m struct{ Version string }
	if json.Unmarshal(data, &m) != nil {
		return ""
	}
	return m.Version
}

var localManifest, _ = assets.ReadFile("edge/manifest.json")
var mailVersion = manifestVersion(localManifest)

func (u *updater) fetch(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "MAIL-Windows")
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if url == latestURL {
			if limit := checkReleaseLimit(resp, time.Now().Unix()); limit != nil {
				return nil, limit
			}
		}
		return nil, errors.New("release unavailable")
	}
	if resp.ContentLength > limit {
		return nil, errUntrusted
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if int64(len(b)) > limit {
		return nil, errUntrusted
	}
	return b, err
}

func (r *githubRelease) asset(name string, limit int64) (githubAsset, error) {
	var found githubAsset
	for _, a := range r.Assets {
		if a.Name != name {
			continue
		}
		digest, err := hex.DecodeString(strings.TrimPrefix(a.Digest, "sha256:"))
		if found.Name != "" || a.Uploader.ID != actionsBot || a.State != "uploaded" ||
			a.Size < 1 || a.Size > limit || a.URL != releasesURL+"download/"+r.Tag+"/"+name ||
			!strings.HasPrefix(a.Digest, "sha256:") || err != nil || len(digest) != sha256.Size {
			return githubAsset{}, errUntrusted
		}
		found = a
	}
	if found.Name == "" {
		return found, errUntrusted
	}
	return found, nil
}

func (u *updater) latest(ctx context.Context) (packageInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	data, err := u.fetch(ctx, latestURL, 1<<20)
	if err != nil {
		return packageInfo{}, err
	}
	var r githubRelease
	if json.Unmarshal(data, &r) != nil || r.Draft || r.Prerelease || !strings.HasPrefix(r.Tag, "v") ||
		r.Page != releasesURL+"tag/"+r.Tag {
		return packageInfo{}, errUntrusted
	}
	v := strings.TrimPrefix(r.Tag, "v")
	if _, ok := versionParts(v); !ok {
		return packageInfo{}, errUntrusted
	}
	if !newer(v, mailVersion) {
		return packageInfo{}, nil
	}
	arch := map[string]string{"amd64": "x64", "arm64": "arm64"}[runtime.GOARCH]
	if arch == "" {
		return packageInfo{}, errUntrusted
	}
	p := packageInfo{version: v}
	p.bundle, err = r.asset("MAIL-"+strings.TrimSuffix(v, ".0")+"-Windows-"+arch+".zip", maxDownload)
	if err != nil {
		return packageInfo{}, err
	}
	p.sums, err = r.asset("SHA256SUMS.txt", 32<<10)
	return p, err
}

func (u *updater) download(ctx context.Context, a githubAsset) ([]byte, error) {
	data, err := u.fetch(ctx, a.URL, a.Size)
	if err == nil && (int64(len(data)) != a.Size || fmt.Sprintf("sha256:%x", sha256.Sum256(data)) != a.Digest) {
		return nil, errUntrusted
	}
	return data, err
}

func (u *updater) verifiedFiles(ctx context.Context, p packageInfo) (map[string][]byte, error) {
	sums, err := u.download(ctx, p.sums)
	if err != nil {
		return nil, err
	}
	count := 0
	for line := range strings.Lines(string(sums)) {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return nil, errUntrusted
		}
		if fields[1] == p.bundle.Name {
			if "sha256:"+fields[0] != p.bundle.Digest {
				return nil, errUntrusted
			}
			count++
		}
	}
	if count != 1 {
		return nil, errUntrusted
	}
	data, err := u.download(ctx, p.bundle)
	if err != nil {
		return nil, err
	}
	return unpackRelease(data, p.version)
}

// Only consume the executable and the known extension resources. Never use
// arbitrary archive names as paths, run a script, or accept extra permissions.
func unpackRelease(data []byte, version string) (map[string][]byte, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(z.File) > 80 {
		return nil, errUntrusted
	}
	allowed := map[string]string{"MAIL/MAIL.exe": "MAIL.exe"}
	entries, _ := fs.ReadDir(assets, "edge")
	const prefix = "MAIL/Edge-AddOn/edge/"
	for _, entry := range entries {
		allowed[prefix+entry.Name()] = "extension/" + entry.Name()
	}
	files := map[string][]byte{}
	for _, f := range z.File {
		name, ok := allowed[f.Name]
		if !ok {
			if strings.HasPrefix(f.Name, prefix) {
				return nil, errUntrusted
			}
			continue
		}
		limit := int64(2 << 20)
		if name == "MAIL.exe" {
			limit = 64 << 20
		}
		if files[name] != nil || !f.Mode().IsRegular() || f.UncompressedSize64 == 0 || f.UncompressedSize64 > uint64(limit) {
			return nil, errUntrusted
		}
		r, err := f.Open()
		if err != nil {
			return nil, errUntrusted
		}
		b, err := io.ReadAll(io.LimitReader(r, limit+1))
		r.Close()
		if err != nil || uint64(len(b)) != f.UncompressedSize64 {
			return nil, errUntrusted
		}
		files[name] = b
	}
	if len(files) != len(allowed) || !validManifest(files["extension/manifest.json"], version) {
		return nil, errUntrusted
	}
	exe, err := pe.NewFile(bytes.NewReader(files["MAIL.exe"]))
	if err != nil {
		return nil, errUntrusted
	}
	defer exe.Close()
	machine := map[string]uint16{"amd64": pe.IMAGE_FILE_MACHINE_AMD64, "arm64": pe.IMAGE_FILE_MACHINE_ARM64}[runtime.GOARCH]
	if _, ok := exe.OptionalHeader.(*pe.OptionalHeader64); !ok || exe.Machine != machine || machine == 0 || exe.Characteristics&pe.IMAGE_FILE_DLL != 0 {
		return nil, errUntrusted
	}
	return files, nil
}

func validManifest(data []byte, version string) bool {
	// Keep the bookmark, CSP, worker, and permission surface identical.
	normalize := func(b []byte) string {
		var m map[string]any
		if json.Unmarshal(b, &m) != nil {
			return ""
		}
		delete(m, "version")
		delete(m, "description")
		normalized, _ := json.Marshal(m)
		return string(normalized)
	}
	return manifestVersion(data) == version && normalize(data) == normalize(localManifest)
}
