package clipboard

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// session has the variables that lead to a desktop session.
type session map[string]string

var sessionVars = []string{"WAYLAND_DISPLAY", "DISPLAY", "XAUTHORITY", "XDG_RUNTIME_DIR"}

func ownSession(context.Context) session {
	s := session{}
	for _, name := range sessionVars {
		if v := os.Getenv(name); v != "" {
			s[name] = v
		}
	}
	return s
}

// managerSession asks systemd. A service can start before the desktop, or stay
// from an earlier one, so its own variables can be missing or old.
func managerSession(ctx context.Context) session {
	out, err := call{output: true}.run(ctx, "systemctl", "--user", "show-environment")
	if err != nil {
		return session{}
	}
	s := session{}
	for line := range strings.Lines(string(out)) {
		name, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		if slices.Contains(sessionVars, name) && v != "" {
			s[name] = v
		}
	}
	return s
}

// display is one way to reach the clipboard.
type display struct {
	wayland bool
	env     []string
}

// errNoDisplay means that nothing answers at a display.
var errNoDisplay = errors.New("no display")

// onDisplay calls use with each display until one answers. A command knows its
// session best from its own variables, and a service from systemd.
func onDisplay(ctx context.Context, service bool, use func(display) error) error {
	sources := []func(context.Context) session{ownSession, managerSession}
	if service {
		slices.Reverse(sources)
	}
	var missing error
	var tried session
	for _, source := range sources {
		s := source(ctx)
		if maps.Equal(s, tried) {
			continue
		}
		tried = s
		env := slices.DeleteFunc(os.Environ(), func(v string) bool {
			name, _, _ := strings.Cut(v, "=")
			// XDG_RUNTIME_DIR stays: systemd-run needs it too.
			return slices.Contains(sessionVars, name) && (name != "XDG_RUNTIME_DIR" || s[name] != "")
		})
		for name, v := range s {
			env = append(env, name+"="+v)
		}
		for _, d := range []struct {
			variable, tool, install string
			wayland                 bool
		}{
			{"WAYLAND_DISPLAY", "wl-copy", "wl-clipboard", true},
			{"DISPLAY", "xclip", "xclip", false},
		} {
			if s[d.variable] == "" {
				continue
			}
			if _, err := exec.LookPath(d.tool); err != nil {
				if missing == nil {
					missing = &UnavailableError{"the clipboard needs " + d.install, howToInstall(d.install)}
				}
				continue
			}
			if err := use(display{d.wayland, env}); !errors.Is(err, errNoDisplay) {
				return err
			}
		}
	}
	if missing != nil {
		return missing
	}
	return ErrNoSession
}

var installers = [][2]string{
	{"pacman", "pacman -S"}, {"apt", "apt install"}, {"dnf", "dnf install"}, {"zypper", "zypper install"}, {"apk", "apk add"},
}

func howToInstall(name string) string {
	for _, m := range installers {
		if _, err := exec.LookPath(m[0]); err == nil {
			return "sudo " + m[1] + " " + name
		}
	}
	return ""
}

// IsInstall reports whether a command from another device is one that birdcp
// suggests. The user is going to run it.
func IsInstall(command string) bool {
	return slices.ContainsFunc(installers, func(m [2]string) bool {
		return command == "sudo "+m[1]+" wl-clipboard" || command == "sudo "+m[1]+" xclip"
	})
}

func (d display) run(ctx context.Context, c call, name string, args ...string) ([]byte, error) {
	c.env = d.env
	out, err := c.run(ctx, name, args...)
	if says(err, "Failed to connect to a Wayland server", "Can't open display") {
		return nil, errNoDisplay
	}
	return out, err
}

// textTypes are the names of UTF-8 text. The STRING of X11 is Latin-1.
var textTypes = []string{"text/plain;charset=utf-8", "UTF8_STRING", "text/plain"}

const secretType = "x-kde-passwordManagerHint"

func (d display) read(ctx context.Context) (Content, error) {
	get := func(kind string) ([]byte, error) {
		return d.run(ctx, call{output: true}, "xclip", "-selection", "clipboard", "-o", "-t", kind)
	}
	list := func() ([]byte, error) { return get("TARGETS") }
	if d.wayland {
		get = func(kind string) ([]byte, error) {
			return d.run(ctx, call{output: true}, "wl-paste", "--no-newline", "--type", kind)
		}
		list = func() ([]byte, error) { return d.run(ctx, call{output: true}, "wl-paste", "--list-types") }
	}
	out, err := list()
	if says(err, "Nothing is copied", "No selection", "TARGETS not available") {
		return Content{}, ErrEmpty
	}
	if err != nil {
		return Content{}, err
	}
	types := strings.Fields(string(out))
	has := func(kind string) bool { return slices.Contains(types, kind) }
	kind, name := Text, ""
	switch i := slices.IndexFunc(textTypes, has); {
	case has(secretType):
		return Content{}, ErrSecret
	case has("text/uri-list") && !has(PNG):
		return Content{}, ErrFile
	// An application that copies an image can add its address as text.
	case i >= 0 && !has("text/uri-list"):
		name = textTypes[i]
	case has(PNG):
		kind, name = PNG, PNG
	default:
		return Content{}, ErrOther
	}
	data, err := get(name)
	if err != nil {
		return Content{}, err
	}
	// A password can have replaced the content after the first look.
	if out, err = list(); err != nil {
		return Content{}, err
	}
	if slices.Contains(strings.Fields(string(out)), secretType) {
		return Content{}, ErrSecret
	}
	return Content{kind, data}, nil
}

// write starts a tool that stays in the background, because on Linux the
// content comes from the program that copied it.
func (d display) write(ctx context.Context, c Content) error {
	tool := []string{"xclip", "-selection", "clipboard", "-in"}
	if c.Type == PNG {
		tool = append(tool, "-t", PNG)
	}
	if d.wayland {
		tool = []string{"wl-copy", "--type", c.Type}
	}
	in := call{stdin: c.Data}
	// systemd ends every process of a service with it, and the clipboard would
	// go too. A scope of its own keeps the tool alive.
	if os.Getenv("INVOCATION_ID") != "" {
		scope := append([]string{"--user", "--scope", "--quiet", "--collect", "--"}, tool...)
		if _, err := d.run(ctx, in, "systemd-run", scope...); err == nil || errors.Is(err, errNoDisplay) {
			return err
		}
	}
	_, err := d.run(ctx, in, tool[0], tool[1:]...)
	return err
}
