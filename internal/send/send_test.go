package send

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/paolomainardi/birdcp/internal/devices"
	"github.com/paolomainardi/birdcp/internal/inbox"
	"github.com/paolomainardi/birdcp/internal/receive"
)

// receiver starts a real receiver on loopback.
func receiver(t *testing.T, allow bool, maxSize int64) (*Client, string) {
	t.Helper()
	dir := t.TempDir()
	in, err := inbox.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { in.Close() })
	s := &receive.Server{
		Inbox:   in,
		Dir:     "~/inbox",
		Log:     slog.New(slog.DiscardHandler),
		MaxSize: maxSize,
		Authorize: func(_ context.Context, a netip.Addr) (devices.Device, error) {
			if !allow {
				return devices.Device{}, errors.New("not yours")
			}
			return devices.Device{Name: "laptop", IP: a}, nil
		},
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return New(Route{
		To:     netip.MustParseAddrPort(srv.Listener.Addr().String()),
		From:   netip.MustParseAddr("127.0.0.1"),
		Verify: func(context.Context) error { return nil },
	}), dir
}

func file(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSendAndReceive(t *testing.T) {
	c, dir := receiver(t, true, 0)
	for _, tc := range []struct{ name, body string }{
		{"notes.txt", "hello"},
		{"empty", ""},
		{"100% città #1?.txt", "odd name"},
		{"big.bin", strings.Repeat("0123456789", 500_000)},
	} {
		sent, err := c.File(t.Context(), file(t, tc.name, tc.body), nil)
		if err != nil || sent.Name != tc.name || sent.Dir != "~/inbox" || sent.Size != int64(len(tc.body)) {
			t.Fatalf("%q: saved as %q, %v", tc.name, sent.Name, err)
		}
		got, err := os.ReadFile(filepath.Join(dir, sent.Name))
		if err != nil || string(got) != tc.body {
			t.Fatalf("%q: content differs (%d bytes), %v", tc.name, len(got), err)
		}
	}
}

func TestRefusedSender(t *testing.T) {
	c, dir := receiver(t, false, 0)
	if _, err := c.File(t.Context(), file(t, "a.txt", "hello"), nil); err == nil || !strings.Contains(err.Error(), "birdcp login") {
		t.Fatalf("err = %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("stored: %v", entries)
	}
}

func TestFileTooLarge(t *testing.T) {
	c, _ := receiver(t, true, 3)
	if _, err := c.File(t.Context(), file(t, "a.txt", "hello"), nil); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("err = %v", err)
	}
}

func TestDirectoryIsRefused(t *testing.T) {
	c, _ := receiver(t, true, 0)
	if _, err := c.File(t.Context(), t.TempDir(), nil); err == nil {
		t.Fatal("a directory was sent")
	}
}

func TestDir(t *testing.T) {
	c, inboxDir := receiver(t, true, 0)
	src := filepath.Join(t.TempDir(), "trip")
	for name, body := range map[string]string{"a.txt": "a", "day 1/100%.txt": "b", "day 1/.hidden": "", "empty/": ""} {
		p := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(p, 0o700); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"trip", "trip (1)"} {
		sent, err := c.Dir(t.Context(), src, nil, func(name string, err error) { t.Errorf("%s: %v", name, err) })
		if err != nil || sent.Name != want || sent.Files != 3 || sent.Skipped != 1 || sent.Size != 2 {
			t.Fatalf("sent = %+v, %v, want %s", sent, err, want)
		}
		got, err := os.ReadFile(filepath.Join(inboxDir, want, "day 1", "100%.txt"))
		if err != nil || string(got) != "b" {
			t.Fatalf("content = %q, %v", got, err)
		}
		if info, err := os.Stat(filepath.Join(inboxDir, want, "empty")); err != nil || !info.IsDir() {
			t.Fatalf("empty folder: %v", err)
		}
	}
}

func TestDirReportsEachProblem(t *testing.T) {
	c, _ := receiver(t, true, 2)
	src := t.TempDir()
	for name, body := range map[string]string{"big": "12345", "ok": "1"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var failed []string
	sent, err := c.Dir(t.Context(), src, nil, func(name string, _ error) { failed = append(failed, name) })
	if err != nil || sent.Files != 1 || strings.Join(failed, ",") != "big" {
		t.Fatalf("sent = %+v, %v, failed %v", sent, err, failed)
	}
}

func TestDirThroughALink(t *testing.T) {
	c, inboxDir := receiver(t, true, 0)
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "photos")
	if err := os.Symlink(src, link); err != nil {
		t.Fatal(err)
	}
	sent, err := c.Dir(t.Context(), link, nil, func(name string, err error) { t.Errorf("%s: %v", name, err) })
	if err != nil || sent.Name != "photos" || sent.Files != 1 {
		t.Fatalf("sent = %+v, %v", sent, err)
	}
	if _, err := os.Stat(filepath.Join(inboxDir, "photos", "a.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestNamedPipeIsRefused(t *testing.T) {
	c, _ := receiver(t, true, 0)
	pipe := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.File(t.Context(), pipe, nil); err == nil || !strings.Contains(err.Error(), "regular") {
		t.Fatalf("err = %v", err)
	}
}

func TestDirPathThroughALinkAndUp(t *testing.T) {
	c, inboxDir := receiver(t, true, 0)
	base := t.TempDir()
	for name, body := range map[string]string{"wrong/photos/a": "wrong", "right/photos/a": "right", "right/sub/b": ""} {
		p := filepath.Join(base, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(base, "right", "sub"), filepath.Join(base, "wrong", "link")); err != nil {
		t.Fatal(err)
	}
	// The system reads this as right/photos, not as wrong/photos.
	if _, err := c.Dir(t.Context(), base+"/wrong/link/../photos", nil, func(name string, err error) { t.Errorf("%s: %v", name, err) }); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(inboxDir, "photos", "a")); string(got) != "right" {
		t.Fatalf("sent the wrong folder: %q", got)
	}
	t.Chdir(filepath.Join(base, "right", "photos"))
	if got := DirName("."); got != "photos" {
		t.Fatalf("DirName(.) = %q", got)
	}
}

func TestEachConnectionIsVerified(t *testing.T) {
	c, dir := receiver(t, true, 0)
	route := Route{
		To:     netip.MustParseAddrPort(strings.TrimPrefix(c.base, "http://")),
		From:   netip.MustParseAddr("127.0.0.1"),
		Verify: func(context.Context) error { return errors.New("NetBird is away") },
	}
	if _, err := New(route).File(t.Context(), file(t, "a.txt", "x"), nil); err == nil || !strings.Contains(err.Error(), "NetBird is away") {
		t.Fatalf("err = %v", err)
	}
	// An address this device does not have, as when NetBird goes down.
	route.From, route.Verify = netip.MustParseAddr("192.0.2.1"), func(context.Context) error { return nil }
	if _, err := New(route).File(t.Context(), file(t, "a.txt", "x"), nil); err == nil {
		t.Fatal("connected from another address")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("stored: %v", entries)
	}
}

func TestFileSwappedDuringTheCopy(t *testing.T) {
	c, dir := receiver(t, true, 0)
	src := t.TempDir()
	secret := file(t, "secret", "secret")
	tree, err := os.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	if err := os.WriteFile(filepath.Join(src, "real"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, make := range map[string]func(string) error{
		"out":  func(p string) error { return os.Symlink(secret, p) },
		"in":   func(p string) error { return os.Symlink("real", p) },
		"pipe": func(p string) error { return syscall.Mkfifo(p, 0o600) },
	} {
		if err := make(filepath.Join(src, name)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.putFrom(t.Context(), tree, name, name, nil); err == nil {
			t.Errorf("%s was sent", name)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("stored: %v", entries)
	}
}

func TestInterruptedCopyContinues(t *testing.T) {
	c, dir := receiver(t, true, 0)
	body := strings.Repeat("0123456789", 3_000_000)
	path := file(t, "big.bin", body)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := c.File(ctx, path, func(stage string, done, total int64) {
		if stage == "Sending" && done > total/2 {
			cancel()
		}
	}); err == nil {
		t.Fatal("the copy was not interrupted")
	}
	// The receiver notices the closed connection a moment later.
	var sent Sent
	var err error
	for range 50 {
		time.Sleep(20 * time.Millisecond)
		if sent, err = c.File(t.Context(), path, nil); err != nil || sent.Resumed > 0 {
			break
		}
	}
	if err != nil || sent.Resumed == 0 || sent.Resumed >= int64(len(body)) {
		t.Fatalf("sent = %+v, %v", sent, err)
	}
	got, err := os.ReadFile(filepath.Join(dir, sent.Name))
	if err != nil || string(got) != body {
		t.Fatalf("content differs: %d bytes, %v", len(got), err)
	}
}

func TestManySmallFiles(t *testing.T) {
	c, dir := receiver(t, true, 0)
	src := filepath.Join(t.TempDir(), "many")
	if err := os.Mkdir(src, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range 300 {
		if err := os.WriteFile(filepath.Join(src, strconv.Itoa(i)), []byte(strconv.Itoa(i)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var last int64
	sent, err := c.Dir(t.Context(), src, func(_ string, done, total int64) {
		if done < last || done > total {
			t.Errorf("progress went from %d to %d of %d", last, done, total)
		}
		last = done
	}, func(name string, err error) { t.Errorf("%s: %v", name, err) })
	if err != nil || sent.Files != 300 {
		t.Fatalf("sent = %+v, %v", sent, err)
	}
	for i := range 300 {
		if got, err := os.ReadFile(filepath.Join(dir, "many", strconv.Itoa(i))); err != nil || string(got) != strconv.Itoa(i) {
			t.Fatalf("%d: %q, %v", i, got, err)
		}
	}
}

func TestTwinFilesContinueTogether(t *testing.T) {
	c, dir := receiver(t, true, 0)
	body := strings.Repeat("0123456789", 500_000)
	src := filepath.Join(t.TempDir(), "twins")
	if err := os.Mkdir(src, 0o700); err != nil {
		t.Fatal(err)
	}
	names := []string{"a", "b", "c", "d"}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256([]byte(body))
	hidden := filepath.Join(dir, ".birdcp-partial-"+hex.EncodeToString(sum[:]))
	if err := os.WriteFile(hidden, []byte(body[:2_000_000]), 0o600); err != nil {
		t.Fatal(err)
	}
	sent, err := c.Dir(t.Context(), src, nil, func(name string, err error) { t.Errorf("%s: %v", name, err) })
	if err != nil || sent.Files != len(names) {
		t.Fatalf("sent = %+v, %v", sent, err)
	}
	for _, name := range names {
		if got, err := os.ReadFile(filepath.Join(dir, "twins", name)); err != nil || string(got) != body {
			t.Errorf("%s: %d bytes, %v", name, len(got), err)
		}
	}
}

func TestErrorsAreForPeople(t *testing.T) {
	dial := func(cause error) error {
		return &url.Error{Op: "Put", URL: "http://100.90.1.3:44144/v1/files/a", Err: &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", cause)}}
	}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{dial(syscall.EHOSTUNREACH), "does not answer"},
		{dial(syscall.EHOSTDOWN), "does not answer"},
		{dial(syscall.ENETUNREACH), "does not answer"},
		{dial(syscall.ETIMEDOUT), "does not answer"},
		{dial(syscall.ECONNREFUSED), "is not running"},
		{dial(syscall.EADDRNOTAVAIL), "netbird up"},
		{&url.Error{Op: "Put", URL: "http://x", Err: errors.New("desktop is not reachable")}, "desktop is not reachable"},
		{&url.Error{Op: "Put", URL: "http://x", Err: io.EOF}, "connection was lost"},
	} {
		if got := explainCopy(tc.err).Error(); !strings.Contains(got, tc.want) || strings.Contains(got, "http://") {
			t.Errorf("%v: %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestHowManyFilesTravelTogether(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int
		want int64
	}{
		{"small", 1, parallel},
		{"large", inbox.ResumeSize, parallelLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex // guards now and most
			var now, most int64
			full := make(chan struct{})
			release := sync.OnceFunc(func() { close(full) })
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if r.Method == http.MethodPut {
					mu.Lock()
					now++
					most = max(most, now)
					if now == tc.want {
						release()
					}
					mu.Unlock()
					// Hold every file until the expected number is here, and a
					// little longer to notice one too many.
					select {
					case <-full:
					case <-time.After(10 * time.Second):
					}
					time.Sleep(50 * time.Millisecond)
					mu.Lock()
					now--
					mu.Unlock()
				}
				_, _ = io.WriteString(w, `{"name":"folder"}`)
			}))
			defer srv.Close()
			c := New(Route{
				To:     netip.MustParseAddrPort(srv.Listener.Addr().String()),
				From:   netip.MustParseAddr("127.0.0.1"),
				Verify: func(context.Context) error { return nil },
			})
			dir := t.TempDir()
			// Exactly one file more than can travel together.
			for i := range tc.want + 1 {
				if err := os.WriteFile(filepath.Join(dir, strconv.FormatInt(i, 10)), make([]byte, tc.size), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := c.Dir(t.Context(), dir, nil, func(name string, err error) { t.Errorf("%s: %v", name, err) }); err != nil {
				t.Fatal(err)
			}
			if most != tc.want {
				t.Fatalf("%d files at once, want %d", most, tc.want)
			}
		})
	}
}

func TestBusyReceiverIsTriedAgain(t *testing.T) {
	var tries atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tries.Add(1) < 3 {
			http.Error(w, "too many transfers at once, try again", http.StatusServiceUnavailable)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if string(body) != "hello" {
			t.Errorf("body = %q", body)
		}
		_, _ = io.WriteString(w, `{"name":"a.txt"}`)
	}))
	defer srv.Close()
	c := New(Route{
		To:     netip.MustParseAddrPort(srv.Listener.Addr().String()),
		From:   netip.MustParseAddr("127.0.0.1"),
		Verify: func(context.Context) error { return nil },
	})
	if sent, err := c.File(t.Context(), file(t, "a.txt", "hello"), nil); err != nil || sent.Name != "a.txt" {
		t.Fatalf("sent = %+v, %v", sent, err)
	}
}

func TestSyncVersionsRefused(t *testing.T) {
	const query = "/v1/sync/0123456789ab/versions?path=sub%2Fa+b.txt"
	for status, want := range map[int]string{
		http.StatusNotFound: "older birdcp", http.StatusForbidden: "does not know this one", http.StatusConflict: "does not sync with you",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.String() != query {
				t.Errorf("asked %s", r.URL)
			}
			http.Error(w, "this folder does not sync with you", status)
		}))
		c := New(Route{
			To:     netip.MustParseAddrPort(srv.Listener.Addr().String()),
			From:   netip.MustParseAddr("127.0.0.1"),
			Verify: func(context.Context) error { return nil },
		})
		if _, err := c.SyncVersions(t.Context(), "0123456789ab", "sub/a b.txt"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%d: %v", status, err)
		}
		srv.Close()
	}
}
