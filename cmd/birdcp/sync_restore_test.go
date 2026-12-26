package main

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/paolomainardi/birdcp/internal/devices"
	"github.com/paolomainardi/birdcp/internal/syncing"
	"github.com/paolomainardi/birdcp/internal/ui"
)

func TestRestoreMistakes(t *testing.T) {
	setup(t)
	notes := filepath.Join(os.Getenv("HOME"), "notes")
	if out, err := syncOut(t, "restore"); err != nil || !strings.Contains(out, "No old version") {
		t.Errorf("nothing in sync: %v\n%s", err, out)
	}
	saveSync(t, func(st *syncing.State) {
		st.Folders = []syncing.Folder{{ID: "0123456789ab", Path: notes, Peers: []syncing.Peer{{Device: "desktop"}}}}
	})
	for _, args := range [][]string{{"-latest"}, {"-version", "x"}, {"-latest", "-json", "a"}, {"-latest", "-version", "x", "a"}, {"a", "b"}} {
		if _, err := syncOut(t, append([]string{"restore"}, args...)...); !errors.Is(err, errUsage) {
			t.Errorf("%v: %v", args, err)
		}
	}
	for _, args := range [][]string{{}, {"-json"}, {filepath.Join(notes, "a.txt")}, {"a.txt"}} {
		if _, err := syncOut(t, append([]string{"restore"}, args...)...); !errors.Is(err, syncing.ErrNoService) {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestChooseVersion(t *testing.T) {
	two := []syncing.Version{{ID: "new"}, {ID: "old"}}
	for _, c := range []struct {
		answer, want string
		list         []syncing.Version
	}{
		{"\n", "new", two},
		{"2\n", "old", two},
		{"3\nyes\n1\n", "new", two},
		{"n\n", "", two},
		{"", "", two}, // the end of the input restores nothing
		{"y\n", "new", two[:1]},
	} {
		got, err := chooseVersion(t.Context(), ui.New(io.Discard), bufio.NewReader(strings.NewReader(c.answer)), c.list)
		if err != nil || got != c.want {
			t.Errorf("%q: %q, %v", c.answer, got, err)
		}
	}
}

func TestCompleteRestore(t *testing.T) {
	setup(t)
	list := func() []devices.Device { return nil }
	for want, args := range map[string][]string{
		"restore\tbring back an old version of a file": {"sync", ""},
		completeFiles: {"sync", "restore", ""},
		"-latest\trestore the version that was replaced last": {"sync", "restore", "-"},
	} {
		if got := candidates(args, list); !slices.Contains(got, want) {
			t.Errorf("%q: missing %q in %q", args, want, got)
		}
	}
}
