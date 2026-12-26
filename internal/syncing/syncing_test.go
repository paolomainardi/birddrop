package syncing

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/paolomainardi/birdcp/internal/devices"
)

const (
	idA = "AAAAAAA-AAAAAAA-AAAAAAA-AAAAAAA-AAAAAAA-AAAAAAA-AAAAAAA-AAAAAAA"
	idB = "BBBBBBB-BBBBBBB-BBBBBBB-BBBBBBB-BBBBBBB-BBBBBBB-BBBBBBB-BBBBBBB"
)

// fakeSyncthing is enough for everything but the sync itself.
func fakeSyncthing(t *testing.T, version string) {
	t.Helper()
	bin := t.TempDir()
	script := `#!/bin/sh
case $1 in
--version) echo 'syncthing ` + version + ` "Test" (go1.27 linux-amd64)' ;;
generate) mkdir -p "${2#--home=}" && echo '<configuration version="52"></configuration>' > "${2#--home=}/config.xml" ;;
device-id) echo ` + idA + ` ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "syncthing"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func newStore(t *testing.T) *Store {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	return &Store{filepath.Join(home, "conf")}
}

func request(name string) Request {
	return Request{ID: "0123456789ab", Name: name, Dir: name, From: Peer{"macbook", idB}}
}

func folder(t *testing.T, parts ...string) string {
	t.Helper()
	dir := filepath.Join(append([]string{os.Getenv("HOME")}, parts...)...)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAskAndAccept(t *testing.T) {
	s := newStore(t)
	fakeSyncthing(t, "v2.2.0")
	r := request("notes")
	for i, want := range []bool{true, false} { // the second one replaces the first
		answer, isNew, err := s.Ask(t.Context(), r)
		if err != nil || answer.SyncthingID != idA || answer.State != Waiting || isNew != want {
			t.Fatalf("ask %d: %+v, new %v, %v", i, answer, isNew, err)
		}
	}
	r.ID = "another00000" // the first answer was lost, and the folder has a new ID
	if _, isNew, err := s.Ask(t.Context(), r); err != nil || isNew {
		t.Fatalf("new %v, %v", isNew, err)
	}
	st, _ := s.Load()
	if len(st.Requests) != 1 || st.Requests[0].ID != r.ID {
		t.Fatalf("requests: %+v", st.Requests)
	}
	if state, _ := s.StateFor("laptop", r.ID); state != Unknown {
		t.Fatalf("another device sees %q", state)
	}
	f, err := s.Accept(r, filepath.Join(os.Getenv("HOME"), "new", "notes"), false)
	if err != nil || f.Name() != "notes" {
		t.Fatalf("%+v, %v", f, err)
	}
	if state, _ := s.StateFor("macbook", r.ID); state != Accepted {
		t.Fatalf("state = %q", state)
	}
	if err := s.Stop(t.Context(), r.ID, ""); err != nil {
		t.Fatal(err)
	}
	if state, _ := s.StateFor("macbook", r.ID); state != Unknown {
		t.Fatalf("state = %q", state)
	}
	if _, err := os.Stat(f.Path); err != nil {
		t.Fatalf("the files are gone: %v", err)
	}
}

func TestAcceptKeepsFilesApart(t *testing.T) {
	s := newStore(t)
	fakeSyncthing(t, "v2.2.0")
	r := request("work")
	if _, _, err := s.Ask(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	dir := folder(t, "work")
	folder(t, "work", ".stfolder") // left by an earlier sync, not a file of the user
	if has, err := HasFiles(dir); has || err != nil {
		t.Fatalf("an empty folder has files: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mine"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Accept(r, dir, false); !errors.Is(err, ErrHasFiles) {
		t.Fatalf("err = %v", err)
	}
	if st, _ := s.Load(); len(st.Requests) != 1 || len(st.Folders) != 0 {
		t.Fatalf("changed: %+v", st)
	}
	if _, err := s.Accept(r, dir, true); err != nil {
		t.Fatal(err)
	}
	// Another device that asks for the same folder would get its files.
	r.From.Device = "laptop"
	if _, _, err := s.Ask(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Accept(r, dir, false); !errors.Is(err, ErrHasFiles) {
		t.Fatalf("one more device: %v", err)
	}
	// Its disk is away: the files that come back are not a reason to merge.
	if err := os.Rename(dir, dir+".away"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Accept(r, dir, false); err == nil || !strings.Contains(err.Error(), "not there") {
		t.Fatalf("missing folder: %v", err)
	}
	if os.Getuid() == 0 {
		return
	}
	closed := folder(t, "closed")
	if err := os.Chmod(closed, 0o300); err != nil {
		t.Fatal(err)
	}
	if _, err := HasFiles(closed); err == nil {
		t.Error("a folder that cannot be read looks empty")
	}
}

func TestQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/a/b": "/a/b", "a b": "'a b'", "it's": `'it'\''s'`, "$(x)": "'$(x)'", "-all": "-- -all", "-a b": "-- '-a b'",
	} {
		if got := Quote(in); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
}

func TestLookup(t *testing.T) {
	newStore(t)
	st := State{Folders: []Folder{{ID: "1", Path: "/gone/notes"}, {ID: "2", Path: "/a/work"}, {ID: "3", Path: "/b/work"}}}
	for name, want := range map[string]string{"/gone/notes": "1", "/gone/notes/": "1", "notes": "1", "/b/work": "3"} {
		if f, err := st.Lookup(name); err != nil || f.ID != want {
			t.Errorf("%s: %+v, %v", name, f, err)
		}
	}
	for name, want := range map[string]string{"work": "more than one", "other": "not in sync"} {
		if _, err := st.Lookup(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTooManyRequests(t *testing.T) {
	s := newStore(t)
	fakeSyncthing(t, "v2.2.0")
	for i := range maxRequests + 1 {
		r := request(fmt.Sprint("folder", i))
		r.ID = fmt.Sprintf("%012d", i)
		_, _, err := s.Ask(t.Context(), r)
		if want := i == maxRequests; errors.Is(err, ErrTooMany) != want {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	r := request("other")
	r.From.Device = "laptop"
	if _, _, err := s.Ask(t.Context(), r); err != nil {
		t.Fatalf("another device has to wait too: %v", err)
	}
}

func TestInvalidRequests(t *testing.T) {
	s := newStore(t)
	for name, change := range map[string]func(*Request){
		"path in the name": func(r *Request) { r.Name = "../x" },
		"hidden":           func(r *Request) { r.Name = ".ssh" },
		"escape":           func(r *Request) { r.Name = "a\x1b[2J" },
		"no name":          func(r *Request) { r.Name = "" },
		"id":               func(r *Request) { r.ID = "../../etc" },
		"syncthing id":     func(r *Request) { r.From.SyncthingID = "x" },
	} {
		r := request("notes")
		change(&r)
		if _, _, err := s.Ask(t.Context(), r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTargetStaysInHome(t *testing.T) {
	for dir, want := range map[string]string{
		"notes": "/h/notes", "Documents/work/notes": "/h/Documents/work/notes",
		"": "/h/notes", "../notes": "/h/notes", "/etc/notes": "/h/notes", ".ssh/notes": "/h/notes", "a//b": "/h/notes",
	} {
		r := Request{Name: "notes", Dir: dir}
		if got := r.Target("/h"); got != want {
			t.Errorf("%q: %q, want %q", dir, got, want)
		}
	}
}

func TestMissingSyncthingSavesNothing(t *testing.T) {
	s := newStore(t)
	for _, prepare := range []func(){
		func() { t.Setenv("PATH", t.TempDir()) },
		func() { t.Setenv("PATH", "/usr/bin:/bin"); fakeSyncthing(t, "v1.30.0") },
	} {
		prepare()
		var missing *MissingError
		if _, _, err := s.Ask(t.Context(), request("notes")); !errors.As(err, &missing) || missing.Install == "" {
			t.Fatalf("err = %v", err)
		}
		if _, err := os.Stat(s.path()); err == nil {
			t.Fatal("something was saved")
		}
	}
}

func TestCheckFolder(t *testing.T) {
	s := newStore(t)
	home := os.Getenv("HOME")
	synced := folder(t, "work")
	folder(t, "work", "inner")
	folder(t, "conf")
	if err := s.Share("0123456789ab", synced, Peer{"macbook", idB}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(synced, filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		home: "whole home", "/": "whole home", filepath.Join(home, "conf"): "settings of birdcp",
		synced: "already in sync", filepath.Join(home, "link"): "already in sync", filepath.Join(synced, "inner"): "inside each other",
		filepath.Join(home, "file"): "not a folder", filepath.Join(home, "missing"): "no such file",
	} {
		if _, err := s.CheckFolder(path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", path, err, want)
		}
	}
	if _, err := s.CheckFolder(folder(t, "workshop")); err != nil {
		t.Errorf("a name that starts the same: %v", err)
	}
}

func TestRenderLeavesOutUnknownDevices(t *testing.T) {
	s := newStore(t)
	st := State{
		Identity: Identity{SyncthingID: idA, APIKey: "k", ConfigVersion: 52},
		Folders: []Folder{
			{ID: "one", Path: `/h/a "b" & <c>`, Peers: []Peer{{"macbook", idB}, {"sold", "OLD"}}},
			{ID: "two", Path: "/h/two", Peers: []Peer{{"sold", "OLD"}}},
		},
	}
	local := netip.MustParseAddrPort("100.64.0.1:44145")
	c := s.render(st, []devices.Device{{Name: "macbook", IP: netip.MustParseAddr("100.64.0.2")}}, local, 44145)
	data, err := xml.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"tcp://100.64.0.2:44145", "100.64.0.2/32", "tcp://100.64.0.1:44145", "<globalAnnounceEnabled>false", "<relaysEnabled>false"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(text, "OLD") || strings.Contains(text, "/h/two") {
		t.Errorf("a device that is gone still syncs:\n%s", text)
	}
	if s.render(st, nil, local, 44145) != nil {
		t.Error("Syncthing runs with nothing to sync")
	}
}

// TestProblemsNameTheFile has the answers of Syncthing 2.2 on a Mac, where two names that differ only in case cannot both exist.
func TestProblemsNameTheFile(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "bcp") // short, for the path of the socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	s := &Store{root}
	if err := os.Mkdir(s.home(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(st *State) error {
		st.Folders = []Folder{{ID: "notes", Path: "/h/notes", Peers: []Peer{{"desktop", idB}}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", s.socket())
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, map[string]string{
			"/rest/system/connections": `{"connections":{"` + idB + `":{"connected":true}}}`,
			"/rest/db/status":          `{"state":"idle","error":"","globalFiles":2,"globalBytes":4,"needBytes":2,"needTotalItems":1,"pullErrors":1}`,
			"/rest/db/completion":      `{"remoteState":"valid","needBytes":0,"needItems":0,"needDeletes":0}`,
			"/rest/folder/errors":      `{"folder":"notes","page":1,"perpage":65536,"errors":[{"path":"Case.txt","error":"syncing: finishing: checking existing file: remote \"Case.txt\" uses different upper or lowercase characters than local \"case.txt\"; change the casing on either side to match the other"}]}`,
		}[r.URL.Path])
	})}
	go func() { _ = srv.Serve(l) }()
	defer srv.Close()
	rows, _, err := s.Status(t.Context(), nil, nil)
	if err != nil || len(rows) != 1 || rows[0].State != Problem || len(rows[0].Problems) != 1 {
		t.Fatalf("%+v, %v", rows, err)
	}
	if p := rows[0].Problems[0]; p.File != "Case.txt" || !strings.Contains(p.Reason, "rename one of them") {
		t.Errorf("problem: %+v", p)
	}
}

func freePort(t *testing.T) uint16 {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return netip.MustParseAddrPort(l.Addr().String()).Port()
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timeout: %s", what)
}

// twoDevices runs two engines with real Syncthings.
func twoDevices(t *testing.T) (ctx context.Context, a, b *Store) {
	t.Helper()
	if _, err := exec.LookPath("syncthing"); err != nil {
		if os.Getenv("BIRDCP_TEST_SYNC") != "" {
			t.Fatal(err)
		}
		t.Skip("syncthing is not installed")
	}
	// Short: the path of a socket has a limit of about 100 characters.
	root, err := os.MkdirTemp("/tmp", "bcp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	t.Setenv("HOME", root)
	a, b = &Store{filepath.Join(root, "a", "conf")}, &Store{filepath.Join(root, "b", "conf")}
	portA, portB := freePort(t), freePort(t)
	lo := netip.MustParseAddr("127.0.0.1")
	list := func() ([]devices.Device, error) {
		return []devices.Device{{Name: "macbook", IP: lo}, {Name: "desktop", IP: lo}}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{}, 2)
	for _, e := range []*Engine{
		{Store: a, Devices: list, Log: slog.New(slog.DiscardHandler), Port: portA, peerPort: portB},
		{Store: b, Devices: list, Log: slog.New(slog.DiscardHandler), Port: portB, peerPort: portA},
	} {
		go func() { e.Run(ctx, lo); done <- struct{}{} }()
	}
	t.Cleanup(func() { cancel(); <-done; <-done })
	waitFor(t, "engine", func() bool { return a.CheckService() == nil && b.CheckService() == nil })
	return ctx, a, b
}

// TestTwoDevices syncs with two real Syncthings.
func TestTwoDevices(t *testing.T) {
	ctx, a, b := twoDevices(t)
	root := os.Getenv("HOME")

	notes := folder(t, "a", "notes")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reads := func(path, text string) func() bool {
		return func() bool { data, err := os.ReadFile(path); return err == nil && string(data) == text }
	}
	write(filepath.Join(notes, "a's $x.txt"), "one")

	own, err := a.Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := Request{ID: "0123456789ab", Name: "notes", Dir: "notes", From: Peer{"macbook", own}}
	answer, _, err := b.Ask(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Share(r.ID, notes, Peer{"desktop", answer.SyncthingID}); err != nil {
		t.Fatal(err)
	}
	status := func(s *Store, other *Store, me string) Status {
		rows, _, err := s.Status(ctx, func(_ context.Context, _, id string) (string, error) { return other.StateFor(me, id) }, nil)
		if err != nil || len(rows) != 1 {
			t.Fatalf("status: %+v, %v", rows, err)
		}
		return rows[0]
	}
	time.Sleep(3 * time.Second)
	if got := status(a, b, "macbook"); got.State != Asked {
		t.Fatalf("before accepting: %+v", got)
	}
	target := filepath.Join(root, "b", "notes")
	if _, err := os.Stat(target); err == nil {
		t.Fatal("something arrived before accepting")
	}
	if _, err := b.Accept(r, target, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "first sync", reads(filepath.Join(target, "a's $x.txt"), "one"))
	waitFor(t, "in sync", func() bool {
		return status(a, b, "macbook").State == InSync && status(b, a, "desktop").State == InSync
	})
	write(filepath.Join(target, "back.txt"), "two")
	waitFor(t, "the other direction", reads(filepath.Join(notes, "back.txt"), "two"))
	if err := os.Remove(filepath.Join(notes, "back.txt")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "deletion", func() bool { _, err := os.Stat(filepath.Join(target, "back.txt")); return err != nil })
	if kept, _ := filepath.Glob(filepath.Join(target, ".stversions", "back*")); len(kept) != 1 {
		t.Fatalf("kept: %v", kept)
	}
	// What Syncthing kept comes back, and reaches the other device.
	stB, _ := b.Load()
	back := versionsOf(t, b, stB.Folders[0], "back.txt")
	if len(back.Versions) != 1 {
		t.Fatalf("versions: %+v", back)
	}
	if _, err := b.Restore(ctx, back, back.Versions[0]); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "restored file", reads(filepath.Join(notes, "back.txt"), "two"))
	// One more folder reaches the running Syncthing, with the same settings.
	more := folder(t, "a", "more")
	write(filepath.Join(more, "m.txt"), "more")
	second := Request{ID: "ba9876543210", Name: "more", Dir: "more", From: r.From}
	if _, _, err := b.Ask(ctx, second); err != nil {
		t.Fatal(err)
	}
	if err := a.Share(second.ID, more, Peer{"desktop", answer.SyncthingID}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := b.Accept(second, filepath.Join(root, "b", "more"), false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "second folder", reads(filepath.Join(root, "b", "more", "m.txt"), "more"))
	t.Logf("second folder in %s", time.Since(start).Round(100*time.Millisecond))
	var now struct {
		Folders []struct {
			ID         string `json:"id"`
			Marker     string `json:"markerName"`
			Watch      bool   `json:"fsWatcherEnabled"`
			Conflicts  int    `json:"maxConflicts"`
			Versioning struct {
				Type   string            `json:"type"`
				Params map[string]string `json:"params"`
			} `json:"versioning"`
		} `json:"folders"`
		Options struct {
			Global bool `json:"globalAnnounceEnabled"`
			Relays bool `json:"relaysEnabled"`
		} `json:"options"`
	}
	st, _ := b.Load()
	if err := b.api(st.Identity.APIKey).get(ctx, "/rest/config", nil, &now); err != nil {
		t.Fatal(err)
	}
	if len(now.Folders) != 2 || now.Options.Global || now.Options.Relays {
		t.Fatalf("config: %+v", now)
	}
	for _, f := range now.Folders {
		if f.Marker != marker || !f.Watch || f.Conflicts == 0 || f.Versioning.Type != "simple" || f.Versioning.Params["cleanoutDays"] != "30" {
			t.Errorf("folder: %+v", f)
		}
	}
	// Files deleted right after a stop stay on the other device.
	if err := a.Stop(ctx, second.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(more, "m.txt")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	if _, err := os.Stat(filepath.Join(root, "b", "more", "m.txt")); err != nil {
		t.Fatalf("deleted after the stop: %v", err)
	}
	if err := b.Stop(ctx, second.ID, ""); err != nil {
		t.Fatal(err)
	}

	// A folder that is not there, for example on a disk that is not mounted,
	// must not look like deleted files.
	if err := os.Rename(notes, notes+".away"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "missing folder", func() bool { return status(a, b, "macbook").State == Problem })
	if _, err := os.Stat(filepath.Join(target, "a's $x.txt")); err != nil {
		t.Fatalf("a missing folder deleted files: %v", err)
	}
	if err := os.Rename(notes+".away", notes); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "folder is back", func() bool { return status(a, b, "macbook").State == InSync })
	if err := b.Stop(ctx, r.ID, ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "stopped", func() bool { return status(a, b, "macbook").State == NotShared })
	write(filepath.Join(notes, "later.txt"), "three")
	time.Sleep(4 * time.Second)
	if _, err := os.Stat(filepath.Join(target, "later.txt")); err == nil {
		t.Fatal("it still syncs after stopping")
	}
	if _, err := os.Stat(filepath.Join(target, "a's $x.txt")); err != nil {
		t.Fatalf("stopping removed the files: %v", err)
	}
}
