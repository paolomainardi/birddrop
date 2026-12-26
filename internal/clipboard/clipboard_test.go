package clipboard

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fakePNG = "\x89PNG\r\n\x1a\nimage"

// fakes makes a PATH with only these scripts, so no test reaches the real
// clipboard. They keep their files in the returned directory, $T.
func fakes(t *testing.T, scripts map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, script := range scripts {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("T", dir)
	for _, name := range append(sessionVars, "INVOCATION_ID") {
		t.Setenv(name, "")
	}
	return dir
}

func written(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Error(err)
	}
	return string(data)
}

const wlPaste = `case "$1" in
--list-types) printf "$TYPES" ;;
*) echo "$*" > $T/args; printf 'caffè\n' ;;
esac`

func TestReadWayland(t *testing.T) {
	for name, tc := range map[string]struct {
		types, args string
		want        error
	}{
		"text":                  {"text/html\\ntext/plain\\ntext/plain;charset=utf-8\\n", "--no-newline --type text/plain;charset=utf-8\n", nil},
		"password":              {"text/plain\\nx-kde-passwordManagerHint\\n", "", ErrSecret},
		"file":                  {"text/uri-list\\ntext/plain\\n", "", ErrFile},
		"image with an address": {"text/uri-list\\ntext/plain\\nimage/png\\n", "--no-newline --type image/png\n", ErrOther}, // the fake is not an image
		"other":                 {"image/jpeg\\n", "", ErrOther},
	} {
		t.Run(name, func(t *testing.T) {
			dir := fakes(t, map[string]string{"wl-copy": "", "wl-paste": wlPaste})
			t.Setenv("WAYLAND_DISPLAY", "wayland-1")
			t.Setenv("TYPES", tc.types)
			c, err := read(t.Context(), "linux")
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v", err)
			}
			if tc.want == nil && (c.Type != Text || string(c.Data) != "caffè\n") {
				t.Errorf("got %q %q", c.Type, c.Data)
			}
			if _, statErr := os.Stat(filepath.Join(dir, "args")); tc.args == "" && statErr == nil {
				t.Error("the content was read")
			}
			if tc.args != "" && written(t, dir, "args") != tc.args {
				t.Errorf("args %q", written(t, dir, "args"))
			}
		})
	}
	t.Run("empty", func(t *testing.T) {
		fakes(t, map[string]string{"wl-copy": "", "wl-paste": "echo Nothing is copied >&2; exit 1"})
		t.Setenv("WAYLAND_DISPLAY", "wayland-1")
		if _, err := read(t.Context(), "linux"); !errors.Is(err, ErrEmpty) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("too large", func(t *testing.T) {
		fakes(t, map[string]string{"wl-copy": "", "wl-paste": `[ "$1" = --list-types ] && echo text/plain || exec /bin/cat /dev/zero`})
		t.Setenv("WAYLAND_DISPLAY", "wayland-1")
		if _, err := read(t.Context(), "linux"); !errors.Is(err, ErrLarge) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestReadX11(t *testing.T) {
	fakes(t, map[string]string{"xclip": `[ "$5" = TARGETS ] && echo "TARGETS UTF8_STRING" || printf "$5"`})
	t.Setenv("DISPLAY", ":0")
	if c, err := read(t.Context(), "linux"); err != nil || string(c.Data) != "UTF8_STRING" {
		t.Fatalf("got %q, %v", c.Data, err)
	}
}

// The tools stay in the background and keep their files open.
const wlCopy = `[ "$WAYLAND_DISPLAY" = wayland-1 ] || { echo "Failed to connect to a Wayland server: No such file or directory" >&2; exit 1; }
echo "$*" > $T/args
/bin/cat > $T/content
/bin/sleep 8 &`

func TestWriteFindsTheSession(t *testing.T) {
	// The variables of the service are from an earlier session.
	dir := fakes(t, map[string]string{
		"wl-copy":     wlCopy,
		"systemctl":   `[ "$*" = "--user show-environment" ] && printf 'HOME=/x\nWAYLAND_DISPLAY=wayland-1\nXDG_RUNTIME_DIR=/run/user/1\n'`,
		"systemd-run": `echo "$*" > $T/scope; while [ "$1" != -- ]; do shift; done; shift; exec "$@"`,
	})
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	t.Setenv("INVOCATION_ID", "1")
	start := time.Now()
	if err := write(t.Context(), "linux", Content{PNG, []byte(fakePNG)}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("waited %s for a tool in the background", took)
	}
	if got := written(t, dir, "content"); got != fakePNG {
		t.Errorf("content %q", got)
	}
	if got := written(t, dir, "args"); got != "--type image/png\n" {
		t.Errorf("args %q", got)
	}
	if got := written(t, dir, "scope"); !strings.HasPrefix(got, "--user --scope ") || strings.Contains(got, "image\n") {
		t.Errorf("scope %q", got)
	}
}

func TestWriteWithoutSystemd(t *testing.T) {
	// Wayland does not answer, X11 does, and systemd-run fails.
	dir := fakes(t, map[string]string{
		"wl-copy": wlCopy, "systemctl": "exit 1", "systemd-run": "echo Failed to connect to bus >&2; exit 1",
		"xclip": `echo "$* $DISPLAY" > $T/args; /bin/cat > $T/content`,
	})
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	t.Setenv("DISPLAY", ":0")
	t.Setenv("INVOCATION_ID", "1")
	if err := write(t.Context(), "linux", Content{Text, []byte("hello")}); err != nil {
		t.Fatal(err)
	}
	if got := written(t, dir, "args") + written(t, dir, "content"); got != "-selection clipboard -in :0\nhello" {
		t.Errorf("got %q", got)
	}
}

func TestUnavailable(t *testing.T) {
	for want, tc := range map[string]struct {
		display string
		scripts map[string]string
	}{
		"there is no desktop session":                                         {"", nil},
		"the clipboard needs wl-clipboard: run `sudo pacman -S wl-clipboard`": {"wayland-1", map[string]string{"pacman": ""}},
		"the clipboard needs wl-clipboard":                                    {"wayland-1", nil},
	} {
		fakes(t, tc.scripts)
		t.Setenv("WAYLAND_DISPLAY", tc.display)
		err := write(t.Context(), "linux", Content{Text, []byte("hello")})
		if _, ok := errors.AsType[*UnavailableError](err); !ok || err.Error() != want {
			t.Errorf("err = %v, want %s", err, want)
		}
	}
	// Nothing answers at the display, as after a logout.
	fakes(t, map[string]string{"wl-copy": wlCopy})
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	if err := write(t.Context(), "linux", Content{Text, []byte("hello")}); err == nil || err.Error() != "there is no desktop session" {
		t.Errorf("err = %v", err)
	}
}

func TestMac(t *testing.T) {
	dir := fakes(t, map[string]string{"osascript": `echo "$6" > $T/path
case "$4" in
*setDataForType*) /bin/cat "$6" > $T/content; echo "$7" > $T/kind ;;
*) case $WHAT in
	image) printf '\211PNG\r\n\032\nimage' > "$6" ;;
	text) printf 'caffè\n' > "$6" ;;
	esac
	echo $WHAT ;;
esac`})
	for what, want := range map[string]struct {
		data string
		err  error
	}{
		"text": {"caffè\n", nil}, "image": {fakePNG, nil}, "empty": {"", ErrEmpty}, "secret": {"", ErrSecret}, "file": {"", ErrFile}, "other": {"", ErrOther},
	} {
		t.Setenv("WHAT", what)
		if c, err := read(t.Context(), "darwin"); !errors.Is(err, want.err) || string(c.Data) != want.data {
			t.Errorf("%s: %q, %v", what, c.Data, err)
		}
	}
	for kind, c := range map[string]Content{"image": {PNG, []byte(fakePNG)}, "text": {Text, []byte("caffè")}} {
		if err := write(t.Context(), "darwin", c); err != nil {
			t.Fatal(err)
		}
		if got := written(t, dir, "content") + written(t, dir, "kind"); got != string(c.Data)+kind+"\n" {
			t.Errorf("%s: %q", kind, got)
		}
	}
	if _, err := os.Stat(filepath.Dir(strings.TrimSpace(written(t, dir, "path")))); err == nil {
		t.Error("the content is still on the disk")
	}
}

func TestPasswordCopiedDuringTheRead(t *testing.T) {
	fakes(t, map[string]string{"wl-copy": "", "wl-paste": `[ "$1" = --list-types ] || { echo password; echo > $T/secret; exit; }
echo text/plain; [ ! -e $T/secret ] || echo x-kde-passwordManagerHint`})
	t.Setenv("WAYLAND_DISPLAY", "wayland-1")
	if c, err := read(t.Context(), "linux"); !errors.Is(err, ErrSecret) || c.Data != nil {
		t.Fatalf("got %q, %v", c.Data, err)
	}
}

func TestIsInstall(t *testing.T) {
	for command, want := range map[string]bool{"sudo apt install xclip": true, "sudo apt install xclip; reboot": false, "sudo rm x": false, "": false} {
		if IsInstall(command) != want {
			t.Errorf("%q: not %v", command, want)
		}
	}
}

func TestCheck(t *testing.T) {
	for _, tc := range []struct {
		c    Content
		want error
	}{
		{Content{Text, []byte("a")}, nil},
		{Content{Text, []byte{0xff}}, ErrOther},
		{Content{PNG, []byte("a")}, ErrOther},
		{Content{"text/html", []byte("a")}, ErrOther},
		{Content{Text, nil}, ErrEmpty},
		{Content{Text, bytes.Repeat([]byte("a"), MaxSize+1)}, ErrLarge},
	} {
		if err := tc.c.Check(); !errors.Is(err, tc.want) {
			t.Errorf("%s, %d bytes: %v, want %v", tc.c.Type, len(tc.c.Data), err, tc.want)
		}
	}
}
