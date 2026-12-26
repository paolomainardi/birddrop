package send

import (
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paolomainardi/birdcp/internal/clipboard"
	"github.com/paolomainardi/birdcp/internal/devices"
	"github.com/paolomainardi/birdcp/internal/inbox"
	"github.com/paolomainardi/birdcp/internal/receive"
)

func TestClipboard(t *testing.T) {
	dir := t.TempDir()
	in, err := inbox.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	var got []string
	var problem error
	var arrived []receive.Arrival
	accept := func(_ context.Context, c clipboard.Content) error {
		got = append(got, c.Type+" "+string(c.Data))
		return problem
	}
	var log strings.Builder
	allow := true
	s := &receive.Server{
		Inbox: in, Dir: "~/inbox", Log: slog.New(slog.NewTextHandler(&log, nil)), Clipboard: accept,
		Received: func(a receive.Arrival) { arrived = append(arrived, a) },
		Authorize: func(context.Context, netip.Addr) (devices.Device, error) {
			if !allow {
				return devices.Device{}, errors.New("not yours")
			}
			return devices.Device{Name: "laptop"}, nil
		},
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	c := New(Route{
		To: netip.MustParseAddrPort(srv.Listener.Addr().String()), From: netip.MustParseAddr("127.0.0.1"),
		Verify: func(context.Context) error { return nil },
	})
	text := clipboard.Content{Type: clipboard.Text, Data: []byte("private words")}

	reply, err := c.Clipboard(t.Context(), text)
	if err != nil || !reply.Copied || reply.Name != "" || len(got) != 1 || got[0] != "text/plain private words" {
		t.Fatalf("reply %+v, %v, got %q", reply, err, got)
	}
	if arrived[0] != (receive.Arrival{From: devices.Device{Name: "laptop"}, Clipboard: "text", Size: 13}) {
		t.Errorf("arrival %+v", arrived[0])
	}

	problem = &clipboard.UnavailableError{Reason: "there is no desktop session"}
	for _, want := range []string{"clipboard.txt", "clipboard (1).txt"} {
		reply, err = c.Clipboard(t.Context(), text)
		if err != nil || reply != (receive.ClipboardReply{Name: want, Dir: "~/inbox", Reason: "there is no desktop session"}) {
			t.Fatalf("reply %+v, %v", reply, err)
		}
		if data, err := os.ReadFile(filepath.Join(dir, want)); err != nil || string(data) != "private words" {
			t.Fatalf("saved %q, %v", data, err)
		}
	}

	// Requests that no birdcp sends.
	before := len(got)
	for name, tc := range map[string]struct {
		kind, sent, body string
		want             int
	}{
		"type":     {"text/html", "a", "a", http.StatusUnsupportedMediaType},
		"charset":  {"text/plain; charset=latin1", "a", "a", http.StatusUnsupportedMediaType},
		"checksum": {"text/plain", "a", "b", http.StatusBadRequest},
		"image":    {"image/png", "a", "a", http.StatusBadRequest},
		"empty":    {"text/plain", "", "", http.StatusBadRequest},
	} {
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/clipboard", strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(tc.sent))
		req.Header.Set("Content-Type", tc.kind)
		req.Header.Set("Content-Digest", receive.FormatDigest(sum[:]))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s: %d, want %d", name, resp.StatusCode, tc.want)
		}
	}

	refused := func(want string) {
		t.Helper()
		if _, err := c.Clipboard(t.Context(), text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
	s.MaxSize = 3
	refused("larger than the other device accepts")
	s.MaxSize, s.Clipboard = 0, nil
	refused("without `-no-clipboard`")
	allow = false
	refused("birdcp login")
	if len(got) != before {
		t.Errorf("a refused clipboard was used: %q", got[before:])
	}
	if strings.Contains(log.String(), "private") {
		t.Errorf("the content is in the log:\n%s", log.String())
	}

	srv.Config.Handler = http.NewServeMux() // before this command existed
	refused("older birdcp")
}
