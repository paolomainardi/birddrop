package main

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/paolomainardi/birdcp/internal/devices"
	"github.com/paolomainardi/birdcp/internal/history"
	"github.com/paolomainardi/birdcp/internal/receive"
)

func TestHistory(t *testing.T) {
	setup(t)
	show := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := run(t.Context(), append([]string{"history"}, args...), &out, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := show(); !strings.Contains(got, "Nothing has arrived yet.\n  → run `birdcp status`") {
		t.Fatalf("empty: %q", got)
	}
	if got := show("-json"); got != "[]\n" {
		t.Fatalf("empty JSON: %q", got)
	}

	inbox := filepath.Join(os.Getenv("HOME"), "in")
	if err := os.Mkdir(inbox, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inbox, "a.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []receive.Arrival{
		{From: devices.Device{Name: "macbook"}, Name: "a.txt", Size: 5},
		{From: devices.Device{Name: "macbook-pro"}, Name: "b.txt"},
		{From: devices.Device{Name: "desktop"}, Name: "photos", Folder: true, Files: 3, Size: 1500},
	} {
		if err := log.Add(entry(a, inbox)); err != nil {
			t.Fatal(err)
		}
	}
	got := show()
	folder, file := strings.Index(got, "photos/  from desktop      3 files, 1.5 kB  moved or deleted\n"), strings.Index(got, "a.txt    from macbook      5 B\n")
	if folder < 0 || file < folder || !strings.HasSuffix(got, "In ~/in\n") {
		t.Errorf("got:\n%s", got)
	}
	if got := show("mac:"); strings.Contains(got, "photos") || !strings.Contains(got, "a.txt") {
		t.Errorf("from the Mac:\n%s", got)
	}
	if got := show("macbook"); strings.Contains(got, "b.txt") || !strings.Contains(got, "a.txt") {
		t.Errorf("from exactly macbook:\n%s", got)
	}
	if got := show("tablet:"); !strings.Contains(got, "Nothing in the list is from tablet") {
		t.Errorf("from the tablet:\n%s", got)
	}
	if got := show("-n", "1"); strings.Contains(got, "a.txt") || !strings.Contains(got, "2 older, -n 0 shows all") {
		t.Errorf("only one:\n%s", got)
	}
	var list []struct {
		Name, Kind, Path string
		Files            int
		Exists           bool
	}
	if err := json.Unmarshal([]byte(show("-json")), &list, json.MatchCaseInsensitiveNames(true)); err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].Kind != "folder" || list[0].Files != 3 || list[0].Exists || !list[2].Exists || list[2].Path != filepath.Join(inbox, "a.txt") {
		t.Errorf("JSON: %+v", list)
	}
}

func TestHistoryOfClipboards(t *testing.T) {
	setup(t)
	log, err := history.Default()
	if err != nil {
		t.Fatal(err)
	}
	mac := devices.Device{Name: "macbook"}
	show := func(a receive.Arrival) string {
		t.Helper()
		if err := log.Add(entry(a, "/in")); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := run(t.Context(), []string{"history"}, &out, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := show(receive.Arrival{From: mac, Clipboard: "text", Size: 5}); !strings.HasSuffix(got, "clipboard, text  from macbook  5 B\n") {
		t.Errorf("on the clipboard:\n%s", got)
	}
	got := show(receive.Arrival{From: mac, Clipboard: "image", Name: "clipboard.png", Size: 9})
	if !strings.Contains(got, "clipboard.png    from macbook  9 B  moved or deleted\n") || !strings.HasSuffix(got, "In /in\n") {
		t.Errorf("saved:\n%s", got)
	}
}

func TestArrivedAt(t *testing.T) {
	now := time.Date(2026, 12, 26, 18, 40, 0, 0, time.Local)
	for want, at := range map[string]time.Time{
		"today 00:10":     time.Date(2026, 12, 26, 0, 10, 0, 0, time.Local),
		"yesterday 23:50": time.Date(2026, 12, 25, 23, 50, 0, 0, time.Local),
		"3 Mar 09:05":     time.Date(2026, 3, 3, 9, 5, 0, 0, time.Local),
		"31 Dec 2025":     time.Date(2025, 12, 31, 9, 5, 0, 0, time.Local),
	} {
		if got := arrivedAt(at, now); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
