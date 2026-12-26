package syncing

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/paolomainardi/birdcp/internal/devices"
)

// realFolder syncs an empty folder with a real Syncthing, and with a device
// that never answers.
func realFolder(t *testing.T) (*Store, Folder) {
	t.Helper()
	if _, err := exec.LookPath("syncthing"); err != nil {
		if os.Getenv("BIRDCP_TEST_SYNC") != "" {
			t.Fatal(err)
		}
		t.Skip("syncthing is not installed")
	}
	made, err := os.MkdirTemp("/tmp", "bcp") // short, for the path of the socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(made) })
	root, err := filepath.EvalSymlinks(made)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", root)
	s := &Store{filepath.Join(root, "conf")}
	lo := netip.MustParseAddr("127.0.0.1")
	list := func() ([]devices.Device, error) { return []devices.Device{{Name: "macbook", IP: lo}}, nil }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	e := &Engine{Store: s, Devices: list, Log: slog.New(slog.DiscardHandler), Port: freePort(t), peerPort: 1}
	go func() { e.Run(ctx, lo); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, "engine", func() bool { return s.CheckService() == nil })
	if _, err := s.Prepare(ctx); err != nil {
		t.Fatal(err)
	}
	other, err := (&Store{filepath.Join(root, "other")}).Prepare(ctx) // Syncthing checks the ID
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Share("0123456789ab", folder(t, "notes"), Peer{"macbook", other}); err != nil {
		t.Fatal(err)
	}
	st, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	f := st.Folders[0]
	waitFor(t, "folder", func() bool { _, err := s.Versions(ctx, f); return err == nil })
	return s, f
}

func put(t *testing.T, dir, name, text string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func versionsOf(t *testing.T, s *Store, f Folder, name string) Kept {
	t.Helper()
	list, err := s.Versions(t.Context(), f)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range list {
		if k.Name == name {
			return k
		}
	}
	return Kept{Folder: f, Name: name}
}

func TestRestoreWithSyncthing(t *testing.T) {
	s, f := realFolder(t)
	for _, name := range []string{"todo.txt", ".env", "Makefile", "sub/a's $x.tar.gz"} {
		base, dir := filepath.Base(name), filepath.Join(versions, filepath.Dir(name))
		ext := filepath.Ext(base)
		old := func(tag string) string {
			return filepath.Join(dir, strings.TrimSuffix(base, ext)+"~"+tag+ext)
		}
		put(t, f.Path, old("20261201-101500"), "one")
		put(t, f.Path, old("20261202-101500"), "two")
		k := versionsOf(t, s, f, name)
		if len(k.Versions) != 2 || k.Versions[0].ID != "20261202-101500" || k.Versions[0].Size != 3 {
			t.Fatalf("%s: %+v", name, k.Versions)
		}
		// The file and its folder are gone.
		if undo, err := s.Restore(t.Context(), k, k.Versions[1]); err != nil || undo != "" {
			t.Fatalf("%s: %q, %v", name, undo, err)
		}
		if got := read(t, f.Path, name); got != "one" {
			t.Fatalf("%s: %q", name, got)
		}
		// A changed file is kept, and can come back.
		put(t, f.Path, name, "mine")
		undo, err := s.Restore(t.Context(), k, k.Versions[0])
		if err != nil || read(t, f.Path, name) != "two" {
			t.Fatalf("%s: %v", name, err)
		}
		k = versionsOf(t, s, f, name)
		if len(k.Versions) != 1 || k.Versions[0].ID != undo {
			t.Fatalf("%s: undo %q, versions %+v", name, undo, k.Versions)
		}
		if _, err := s.Restore(t.Context(), k, k.Versions[0]); err != nil || read(t, f.Path, name) != "mine" {
			t.Fatalf("%s: undo: %v", name, err)
		}
	}
	// A version that went away meanwhile leaves the file as it is.
	k := Kept{Folder: f, Name: "todo.txt"}
	if _, err := s.Restore(t.Context(), k, Version{ID: "20250101-101500"}); err == nil || read(t, f.Path, "todo.txt") != "mine" {
		t.Fatalf("missing version: %v", err)
	}
	if got := versionsOf(t, s, f, "todo.txt"); len(got.Versions) != 1 {
		t.Errorf("versions after a failure: %+v", got.Versions)
	}
	// Another content with the same size and time still reaches other devices.
	put(t, f.Path, "todo.txt", "aaaa")
	put(t, f.Path, ".stversions/todo~20261204-101500.txt", "bbbb")
	same := time.Now().Add(-time.Hour)
	for _, name := range []string{"todo.txt", ".stversions/todo~20261204-101500.txt"} {
		if err := os.Chtimes(filepath.Join(f.Path, name), same, same); err != nil {
			t.Fatal(err)
		}
	}
	k = versionsOf(t, s, f, "todo.txt")
	i := slices.IndexFunc(k.Versions, func(v Version) bool { return v.ID == "20261204-101500" })
	if _, err := s.Restore(t.Context(), k, k.Versions[i]); err != nil || read(t, f.Path, "todo.txt") != "bbbb" {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(f.Path, "todo.txt")); err != nil || info.ModTime().Equal(same) {
		t.Errorf("Syncthing would not see the change: %v", err)
	}
	// A link must not lead out of the folder.
	outside := folder(t, "outside")
	put(t, f.Path, ".stversions/gone/x~20261201-101500.txt", "old")
	if err := os.Symlink(outside, filepath.Join(f.Path, "gone")); err != nil {
		t.Fatal(err)
	}
	k = versionsOf(t, s, f, "gone/x.txt")
	if _, err := s.Restore(t.Context(), k, k.Versions[0]); err == nil || !strings.Contains(err.Error(), "not a folder any more") {
		t.Errorf("below a link: %v", err)
	}
	if left, _ := os.ReadDir(outside); len(left) != 0 {
		t.Errorf("written outside of the folder: %v", left)
	}

	// Only a device that syncs the folder learns that versions exist.
	put(t, f.Path, ".stversions/todo~20261203-101500.txt", "three")
	if got, err := s.VersionsFor(t.Context(), "macbook", f.ID, "todo.txt"); err != nil || len(got.Replaced) != 3 {
		t.Errorf("shared: %+v, %v", got, err)
	}
	if got, err := s.VersionsFor(t.Context(), "macbook", f.ID, "other.txt"); err != nil || got.Replaced == nil || len(got.Replaced) != 0 {
		t.Errorf("no versions: %+v, %v", got, err)
	}
	if _, err := s.VersionsFor(t.Context(), "tablet", f.ID, "todo.txt"); !errors.Is(err, ErrNotShared) {
		t.Errorf("another device: %v", err)
	}
	if err := os.Rename(f.Path, f.Path+".away"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Versions(t.Context(), f); err == nil || !strings.Contains(err.Error(), "bring it back") {
		t.Errorf("missing folder: %v", err)
	}
}

func TestArchiveNeverReplaces(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	seen := map[string]bool{}
	for _, text := range []string{"one", "two", "three"} { // in the same second
		put(t, dir, "sub/a.txt", text)
		old, err := archive(root, "sub/a.txt")
		if err != nil || seen[old.path] || read(t, dir, old.path) != text {
			t.Fatalf("%s: %+v, %v", text, old, err)
		}
		seen[old.path] = true
	}
	if old, err := archive(root, "sub/a.txt"); err != nil || old.path != "" {
		t.Errorf("no file: %+v, %v", old, err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"link": "is a link now", "sub": "is a folder now"} {
		if _, err := archive(root, name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Lstat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s is gone: %v", name, err)
		}
	}
	put(t, dir, "from", "new")
	put(t, dir, "to", "old")
	if err := takeOut(root, "from", "to"); !errors.Is(err, fs.ErrExist) || read(t, dir, "to") != "old" {
		t.Errorf("replaced a file: %v", err)
	}
}

func TestLocate(t *testing.T) {
	newStore(t)
	home, err := filepath.EvalSymlinks(os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	notes := folder(t, "notes", "sub")
	st := State{Folders: []Folder{{ID: "1", Path: filepath.Join(home, "notes")}, {ID: "2", Path: "/gone/work"}}}
	for link, to := range map[string]string{"link": filepath.Dir(notes), "deep": notes, "notes/file": "/etc/passwd", "notes/out": "/etc"} {
		if err := os.Symlink(to, filepath.Join(home, link)); err != nil {
			t.Fatal(err)
		}
	}
	// The temporary folder of a Mac is behind a link, and here the synced folder
	// is gone too.
	if err := os.Symlink(home, filepath.Join(home, "var")); err != nil {
		t.Fatal(err)
	}
	st.Folders = append(st.Folders, Folder{ID: "3", Path: home + "/var/away"})
	for path, want := range map[string]string{
		home + "/var/notes/gone/a.txt": "1 gone/a.txt", home + "/var/away/b/a.txt": "3 b/a.txt", home + "/away/a.txt": "3 a.txt",
		home + "/notes": "1 .", home + "/notes/a.txt": "1 a.txt", home + "/notes/gone/b/a.txt": "1 gone/b/a.txt",
		home + "/link/a.txt": "1 a.txt", home + "/link": "1 .", home + "/deep/a.txt": "1 sub/a.txt",
		home + "/notes/file": "1 file", "/gone/work/x/y": "2 x/y",
		home + "/notes/out/passwd": "", home + "/notes2/a.txt": "", home: "", "/": "",
	} {
		f, name, ok := st.Locate(path)
		if got := strings.TrimSpace(f.ID + " " + name); ok != (want != "") || got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
}

func TestValidPath(t *testing.T) {
	for name, want := range map[string]bool{
		"a.txt": true, "a/b c/.env": true, "a..b": true,
		"": false, ".": false, "..": false, "../a": false, "a/../../b": false, "a/../b": false, "/etc/passwd": false, "a//b": false, "a/": false,
		"a\x00b": false, "a\xff": false, ".stversions/a": false, ".stfolder": false, strings.Repeat("a/", 3000) + "a": false,
	} {
		if ValidPath(name) != want {
			t.Errorf("%q: %v", name, !want)
		}
	}
}
