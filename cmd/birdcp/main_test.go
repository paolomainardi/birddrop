package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/paolomainardi/birdcp/internal/devices"
	"github.com/paolomainardi/birdcp/internal/notify"
	"github.com/paolomainardi/birdcp/internal/receive"
)

// setup installs a fake netbird command and a device list.
func setup(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
cat <<'JSON'
{"daemonStatus":"Connected","netbirdIp":"127.0.0.1/8","management":{"url":"https://nb.example","connected":true},
 "peers":{"details":[
  {"fqdn":"desktop.nb.example","netbirdIp":"127.0.0.2","status":"Connected"},
  {"fqdn":"coworker.nb.example","netbirdIp":"127.0.0.3","status":"Connected"},
  {"fqdn":"renamed.nb.example","netbirdIp":"127.0.0.4","status":"Connected"}]}}
JSON
`
	if err := os.WriteFile(filepath.Join(bin, "netbird"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	path, err := devices.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	snap := &devices.Snapshot{Owner: "ada@example.com", UserID: "u1", ManagementURL: "https://nb.example", Devices: []devices.Device{
		{Name: "laptop", IP: netip.MustParseAddr("127.0.0.1")},
		{Name: "desktop", IP: netip.MustParseAddr("127.0.0.2")},
		{Name: "tablet", IP: netip.MustParseAddr("127.0.0.4")},
	}}
	if err := snap.Save(path); err != nil {
		t.Fatal(err)
	}
}

func TestAuthorize(t *testing.T) {
	setup(t)
	for addr, want := range map[string]bool{
		"127.0.0.2": true,
		"127.0.0.3": false, // reachable, owned by someone else
		"127.0.0.4": false, // the address now belongs to another peer
		"127.0.0.9": false, // unknown
	} {
		_, err := authorize(t.Context(), netip.MustParseAddr(addr))
		if (err == nil) != want {
			t.Errorf("%s: err = %v", addr, err)
		}
	}
}

func TestDevices(t *testing.T) {
	setup(t)
	var out bytes.Buffer
	if err := run(t.Context(), []string{"devices"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"laptop   this device", "desktop  online", "tablet   not reachable"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
}

func TestSendOnlyToOwnDevices(t *testing.T) {
	setup(t)
	for _, device := range []string{"coworker", "tablet", "laptop"} {
		var out bytes.Buffer
		if err := run(t.Context(), []string{"main.go", device + ":"}, &out, &out); err == nil {
			t.Errorf("sent to %s", device)
		}
	}
}

func TestReceiveStopsCleanly(t *testing.T) {
	setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	var log bytes.Buffer
	if err := run(ctx, []string{"receive", "-port", "44199"}, &log, &log); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "127.0.0.1:44199") {
		t.Fatalf("not bound to the NetBird address: %s", log.String())
	}
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"nope"}, {"main.go"}, {"desktop:"}, {"main.go", ":"}, {"main.go", "desktop"}, {"main.go", "desktop:dir"}, {"service"}, {"receive", "-port", "0"}, {"receive", "-max-size", "-1"}, {"history", "a", "desktop:"}, {"history", "-n", "-1"}, {"clip"}, {"clip", "desktop"}, {"clip", ":"}, {"clip", "a", "desktop:"}} {
		var out bytes.Buffer
		if err := run(t.Context(), args, &out, &out); !errors.Is(err, errUsage) || out.Len() == 0 {
			t.Errorf("%v: err = %v, output %q", args, err, out.String())
		}
	}
}

func TestShortDir(t *testing.T) {
	t.Setenv("HOME", "/home/ada")
	for dir, want := range map[string]string{
		"/home/ada/Downloads": "~/Downloads",
		"/home/ada":           "~",
		"/home/adam/x":        "/home/adam/x",
		"/srv/files":          "/srv/files",
	} {
		if got := shortDir(dir); got != want {
			t.Errorf("shortDir(%q) = %q, want %q", dir, got, want)
		}
	}
}

func TestParseMixed(t *testing.T) {
	for _, tc := range []struct {
		args, want string
		recursive  bool
	}{
		{"-r desk dir", "desk dir", true},
		{"desk -r dir", "desk dir", true},
		{"desk dir -r", "desk dir", true},
		{"desk -- -r", "desk -r", false},
		{"-- desk -r", "desk -r", false},
		{"desk a b", "desk a b", false},
	} {
		fs := newFlags("", io.Discard)
		r := recursiveFlag(fs)
		got, err := parseMixed(fs, strings.Fields(tc.args))
		if err != nil || strings.Join(got, " ") != tc.want || *r != tc.recursive {
			t.Errorf("%s: %v, r=%v, %v", tc.args, got, *r, err)
		}
	}
}

// Completing "birdcp a.txt desktop:" must never start the copy.
func TestCompletionNeverCopies(t *testing.T) {
	setup(t)
	var out, errOut bytes.Buffer
	if err := run(t.Context(), []string{"__complete", "main.go", "desktop:"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if errOut.Len() != 0 || strings.Contains(out.String(), "To ") {
		t.Fatalf("copied: %q %q", out.String(), errOut.String())
	}
}

func TestAbsPathKeepsTheMeaning(t *testing.T) {
	t.Chdir(t.TempDir())
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"link/../x": wd + "/link/../x", "/a/../b": "/a/../b"} {
		if got, err := absPath(path); err != nil || got != want {
			t.Errorf("absPath(%q) = %q, %v", path, got, err)
		}
	}
}

func TestSkill(t *testing.T) {
	var out, errOut bytes.Buffer
	if err := run(t.Context(), []string{"skill"}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "---\nname: birdcp\n") || errOut.Len() != 0 {
		t.Fatalf("got %.40q, %q", out.String(), errOut.String())
	}
}

func TestSkillInstall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	install := func(args ...string) error {
		return run(t.Context(), append([]string{"skill", "install"}, args...), io.Discard, io.Discard)
	}
	standard := filepath.Join(home, ".agents", "skills", "birdcp", "SKILL.md")
	claude := filepath.Join(home, ".claude", "skills", "birdcp", "SKILL.md")
	if err := install(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude")); err == nil {
		t.Fatal("made a directory for an agent that is not used")
	}
	if err := os.Mkdir(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(standard, []byte("my changes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := install(); !errors.Is(err, errFailed) {
		t.Fatalf("err = %v", err)
	}
	if got, _ := os.ReadFile(standard); string(got) != "my changes" {
		t.Fatal("the user's changes were replaced")
	}
	if err := install("-f"); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(home, "other")
	if err := install("-path", other); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{standard, claude, filepath.Join(other, "birdcp", "SKILL.md")} {
		if got, err := os.ReadFile(file); err != nil || !strings.HasPrefix(string(got), "---\nname: birdcp\n") {
			t.Errorf("%s: %.20q, %v", file, got, err)
		}
	}
}

func TestArrivalNote(t *testing.T) {
	from := devices.Device{Name: "macbook"}
	for want, a := range map[notify.Note]receive.Arrival{
		{Title: "File from macbook", Message: "a.txt", Path: "/in/a.txt"}:                               {From: from, Name: "a.txt"},
		{Title: "Folder from macbook", Message: "photos, 1 file", Path: "/in/photos"}:                   {From: from, Name: "photos", Files: 1, Folder: true},
		{Title: "Clipboard from macbook", Message: "The text is ready to paste"}:                        {From: from, Clipboard: "text"},
		{Title: "Clipboard from macbook", Message: "Saved as clipboard.png", Path: "/in/clipboard.png"}: {From: from, Clipboard: "image", Name: "clipboard.png"},
	} {
		if got := arrivalNote(a, "/in"); got != want {
			t.Errorf("%+v, want %+v", got, want)
		}
	}
	if got := arrivalPath(receive.Arrival{Name: "a.txt"}, "/link/../in/"); got != "/link/../in/a.txt" {
		t.Errorf("path %q", got)
	}
}
