package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	settingsName = "updates.json"
	nativeName   = "native-host.json"
	pendingName  = "update.pending"
)

type updater struct {
	dir, exe string
	client   *http.Client
}
type updateSettings struct {
	Disabled bool   `json:"disabled,omitempty"`
	Checked  int64  `json:"checked,omitempty"`
	Attempt  int64  `json:"attempt,omitempty"`
	Latest   string `json:"latest,omitempty"`
	Failure  string `json:"failure,omitempty"`
	RetryAt  int64  `json:"retryAt,omitempty"`
	Retired  string `json:"retired,omitempty"`
}
type updateStatus struct {
	Current string `json:"current"`
	Latest  string `json:"latest,omitempty"`
	Auto    bool   `json:"auto"`
	Managed bool   `json:"managed"`
	Checked int64  `json:"checked,omitempty"`
	State   string `json:"state"`
	RetryAt int64  `json:"retryAt,omitempty"`
}

func (s *updateStatus) setFailure(err error) {
	var limit *releaseLimit
	switch {
	case errors.As(err, &limit):
		s.State, s.RetryAt = "limited", limit.retryAt
	case errors.Is(err, errUntrusted):
		s.State = "invalid"
	default:
		s.State = "network"
	}
}

func favoriteUpdater() *updater {
	base, err := os.UserCacheDir()
	if err != nil || !filepath.IsAbs(base) {
		return nil
	}
	exe, err := os.Executable()
	dir := filepath.Join(base, favoritesFolder)
	if err != nil || !strings.EqualFold(filepath.Dir(exe), dir) {
		return nil
	}
	u := &updater{dir, exe, updateHTTP}
	// A browser shutdown can cut off the native process mid-commit.
	if _, err := os.Stat(filepath.Join(dir, pendingName)); err == nil {
		u.run(context.Background(), "updateStatus")
	}
	return u
}

func saveSettings(root *os.Root, p updateSettings) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return writeSetupFile(root, settingsName, data)
}

func (u *updater) run(ctx context.Context, op string) *updateStatus {
	s := &updateStatus{Current: mailVersion, State: "idle", Managed: u != nil && u.dir != ""}
	if !s.Managed {
		if op == "updateCheck" {
			p, err := (&updater{client: updateHTTP}).latest(ctx)
			switch {
			case err != nil:
				s.setFailure(err)
			case p.version != "":
				s.State = "available"
				s.Latest = p.version
			default:
				s.State = "current"
			}
			if err == nil {
				s.Checked = time.Now().Unix()
			}
		}
		return s
	}
	root, err := os.OpenRoot(u.dir)
	if err != nil {
		s.State = "disk"
		return s
	}
	defer root.Close()
	lock, err := lockUpdate(root)
	if err != nil {
		s.State = "busy"
		return s
	}
	defer lock.Close()
	var prefs updateSettings
	if data, err := root.ReadFile(settingsName); err == nil {
		if json.Unmarshal(data, &prefs) != nil {
			s.State = "disk"
			return s
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		s.State = "disk"
		return s
	}
	s.Auto = !prefs.Disabled
	s.Checked = prefs.Checked
	if newer(prefs.Latest, mailVersion) {
		s.Latest = prefs.Latest
	}
	if s.Checked != 0 {
		s.State = "current"
	}
	if s.Latest != "" {
		s.State = "available"
	}
	if prefs.Failure != "" {
		s.State = prefs.Failure
		if s.State == "limited" {
			s.RetryAt = prefs.RetryAt
		}
	}
	// Another tab may still have a pipe to a previous binary.
	if !u.isCurrent(root) {
		m, _ := root.ReadFile("extension/manifest.json")
		if v := manifestVersion(m); newer(v, mailVersion) {
			s.State = "ready"
			s.Latest = v
		} else {
			s.State = "repair"
		}
		return s
	}
	if err := u.recover(root); err != nil {
		s.State = "repair"
		return s
	}
	// Only remove a previous versioned helper recorded by a successful
	// update, once a newer host has itself started. Never touch MAIL.exe.
	if newer(mailVersion, prefs.Retired) {
		err := root.Remove("MAIL-" + prefs.Retired + ".exe")
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			prefs.Retired = ""
			_ = saveSettings(root, prefs)
		}
	}
	if op == "updateOff" || op == "updateOn" {
		prefs.Disabled = op == "updateOff"
		if !prefs.Disabled && s.Latest != "" {
			prefs.Attempt = 0
		}
		if saveSettings(root, prefs) != nil {
			s.State = "disk"
			return s
		}
		s.Auto = !prefs.Disabled
		return s
	}
	now := time.Now().Unix()
	if op == "updateStatus" {
		return s
	}
	if op == "updateAuto" {
		githubWait := s.State == "limited" && s.RetryAt > prefs.Attempt && s.RetryAt-prefs.Attempt <= 86400 && now >= prefs.Attempt
		if prefs.Disabled || (githubWait && now < s.RetryAt) ||
			(!githubWait && now >= prefs.Attempt && now-prefs.Attempt < 3600) ||
			(prefs.Failure == "" && now >= prefs.Checked && now-prefs.Checked < 86400 && s.Latest == "") {
			return s
		}
	}
	prefs.Attempt = now
	if saveSettings(root, prefs) != nil {
		s.State = "disk"
		return s
	}
	s.RetryAt = 0
	info, err := u.latest(ctx)
	if err == nil {
		prefs.Checked = now
		prefs.Latest = info.version
		s.Latest = info.version
		s.Checked = now
		s.State = "current"
		if info.version != "" {
			s.State = "available"
			if op == "updateInstall" || op == "updateAuto" {
				var files map[string][]byte
				files, err = u.verifiedFiles(ctx, info)
				if err == nil {
					if ctx.Err() != nil {
						return s
					}
					s.State = "ready"
					if err := u.apply(root, info.version, files); err != nil {
						s.State = "disk"
					}
				}
			}
		}
	}
	if err != nil {
		s.setFailure(err)
	}
	if s.State == "ready" && filepath.Base(u.exe) == "MAIL-"+mailVersion+".exe" {
		prefs.Retired = mailVersion
	}
	prefs.Failure = ""
	prefs.RetryAt = s.RetryAt
	switch s.State {
	case "disk", "network", "invalid", "limited":
		prefs.Failure = s.State
	}
	if saveSettings(root, prefs) != nil && s.State != "ready" {
		s.State = "disk"
	}
	return s
}

func (u *updater) isCurrent(root *os.Root) bool {
	want, err := nativeManifest(u.exe)
	b, e := root.ReadFile(nativeName)
	return err == nil && e == nil && bytes.Equal(want, b)
}

// The host manifest is the commit point. Edge starts the selected executable
// on the next connection. Never terminate a running host or touch its vault.
func (u *updater) apply(root *os.Root, version string, files map[string][]byte) error {
	if !newer(version, mailVersion) || !u.isCurrent(root) {
		return errUntrusted
	}
	name := "MAIL-" + version + ".exe"
	manifest, err := nativeManifest(filepath.Join(u.dir, name))
	if err != nil {
		return err
	}
	if err = writeSetupFile(root, name, files["MAIL.exe"]); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			root.Remove(name)
			u.recover(root)
		}
	}()
	if err = writeSetupFile(root, pendingName, []byte(mailVersion)); err != nil {
		return err
	}
	var paths []string
	for path := range files {
		if path != "MAIL.exe" && path != "extension/manifest.json" {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	for _, path := range append(paths, "extension/manifest.json") {
		if err = writeSetupFile(root, path, files[path]); err != nil {
			return err
		}
	}
	if err = writeSetupFile(root, nativeName, manifest); err != nil {
		return err
	}
	committed = true
	root.Remove(pendingName)
	return nil
}

// Recover after abrupt termination, including Edge closing a native pipe.
// The previous executable contains an exact backup of its own UI.
func (u *updater) recover(root *os.Root) error {
	pending, err := root.ReadFile(pendingName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if string(pending) == mailVersion {
		if err = writeExtension(root); err != nil {
			return err
		}
	}
	return root.Remove(pendingName)
}
