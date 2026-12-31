package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Release CI uses the actual packaged x64 GUI executable in a temporary
// installation. No registry change, Edge profile, vault access or network.
func TestUpdatePackagedHost(t *testing.T) {
	path := os.Getenv("MAIL_TEST_ZIP")
	if path == "" {
		t.Skip("requires packaged release")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	version := mailVersion
	files, err := unpackRelease(data, version)
	if err != nil {
		t.Fatal(err)
	}
	u, root := fakeUpdater(t)
	t.Setenv("LOCALAPPDATA", filepath.Dir(u.dir))
	mailVersion = "1.0.0"
	defer func() { mailVersion = version }()
	if err = u.apply(root, version, files); err != nil {
		t.Fatal(err)
	}
	var host struct{ Path string }
	raw, err := root.ReadFile(nativeName)
	if err != nil || json.Unmarshal(raw, &host) != nil || host.Path != filepath.Join(u.dir, "MAIL-"+version+".exe") {
		t.Fatal("invalid host switch", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, host.Path, extensionOrigin)
	var input bytes.Buffer
	message := []byte(`{"op":"updateStatus"}`)
	binary.Write(&input, binary.LittleEndian, uint32(len(message)))
	input.Write(message)
	cmd.Stdin = &input
	reply, err := cmd.Output()
	if err != nil || len(reply) < 4 || int(binary.LittleEndian.Uint32(reply)) != len(reply)-4 {
		t.Fatalf("native pipe: %v (%d bytes)", err, len(reply))
	}
	var r response
	if json.Unmarshal(reply[4:], &r) != nil || r.Update == nil || r.Update.Current != version || !r.Update.Managed || !r.Update.Auto || r.Update.State != "idle" {
		t.Fatalf("unexpected status %s", reply[4:])
	}
}
