package main

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/paolomainardi/birdcp/internal/history"
	"github.com/paolomainardi/birdcp/internal/receive"
	"github.com/paolomainardi/birdcp/internal/ui"
)

type historyOptions struct {
	json *bool
	n    *int
}

func historyFlags(fs *flag.FlagSet) historyOptions {
	return historyOptions{
		json: fs.Bool("json", false, "print the list as JSON, for scripts and agents"),
		n:    fs.Int("n", 20, "how many to show, 0 for all"),
	}
}

type historyJSON struct {
	history.Entry `json:",inline"`
	// Exists is false when there is no file, or not any more.
	Exists bool `json:"exists"`
}

func runHistory(args []string, stdout, stderr io.Writer) error {
	fs := newFlags("history [-n <number>] [-json] [<device>:]", stderr)
	opts := historyFlags(fs)
	args, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(args) > 1 && strings.HasSuffix(args[len(args)-1], ":") {
		printError(ui.New(stderr), errors.New("`birdcp history` takes only a device: run `birdcp ./history <device>:` to send a file with that name"))
		return errUsage
	}
	if len(args) > 1 || *opts.n < 0 {
		fs.Usage()
		return errUsage
	}
	log, err := history.Default()
	if err != nil {
		return err
	}
	list, err := log.Load()
	if err != nil {
		return err
	}
	device := ""
	if len(args) == 1 {
		// Not from the device list: an entry can be from a device that is gone.
		device = strings.ToLower(strings.TrimSuffix(args[0], ":"))
		exact := slices.ContainsFunc(list, func(e history.Entry) bool { return e.Device == device })
		list = slices.DeleteFunc(list, func(e history.Entry) bool {
			return e.Device != device && (exact || !strings.Contains(e.Device, device))
		})
	}
	older := 0
	if *opts.n > 0 && len(list) > *opts.n {
		older, list = len(list)-*opts.n, list[:*opts.n]
	}
	if *opts.json {
		out := make([]historyJSON, len(list))
		for i, e := range list {
			out[i] = historyJSON{e, stillThere(e)}
		}
		if err := json.MarshalWrite(stdout, out, jsontext.WithIndent("  ")); err != nil {
			return err
		}
		_, err := fmt.Fprintln(stdout)
		return err
	}
	u := ui.New(stdout)
	if len(list) == 0 {
		if device != "" {
			u.Line("Nothing in the list is from ", ui.Clean(device), ".")
			u.Hint("run `birdcp history` to see all of it")
			return nil
		}
		u.Line("Nothing has arrived yet.")
		u.Hint("run `birdcp status` to see whether this device can receive")
		return nil
	}
	printHistory(u, list, time.Now())
	if older > 0 {
		u.Line(u.Dim(fmt.Sprintf("%d older, -n 0 shows all", older)))
	}
	return nil
}

func stillThere(e history.Entry) bool {
	_, err := os.Lstat(e.Path)
	return err == nil || errors.Is(err, os.ErrPermission)
}

func printHistory(u *ui.UI, list []history.Entry, now time.Time) {
	type row struct{ when, name, device string }
	rows := make([]row, len(list))
	var when, name, device int
	for i, e := range list {
		r := row{arrivedAt(e.Time, now), ui.Clean(e.Name), ui.Clean(e.Device)}
		switch {
		case e.Kind == history.Folder:
			r.name += "/"
		case e.Path == "":
			r.name = "clipboard, " + r.name
		}
		rows[i] = r
		when, name, device = max(when, len(r.when)), max(name, len([]rune(r.name))), max(device, len(r.device))
	}
	name = min(name, maxNameWidth)
	dir := ""
	if i := slices.IndexFunc(list, func(e history.Entry) bool { return e.Path != "" }); i >= 0 {
		dir = filepath.Dir(list[i].Path)
	}
	for i, e := range list {
		r := rows[i]
		about := ui.Size(e.Size)
		if e.Kind == history.Folder {
			about = contents(e.Files, e.Size)
		}
		if d := filepath.Dir(e.Path); e.Path != "" && d != dir {
			about += "  in " + ui.Clean(shortDir(d))
		}
		shown := ui.Pad(r.name, name)
		if e.Path == "" || stillThere(e) {
			shown = u.Bold(shown)
		} else {
			shown = u.Dim(shown)
			about += "  moved or deleted"
		}
		u.Line(u.Dim(ui.Pad(r.when, when)), "  ", shown, "  from ", ui.Pad(r.device, device), "  ", u.Dim(about))
	}
	if dir != "" {
		u.Line(u.Dim("In "), ui.Clean(shortDir(dir)))
	}
}

// arrivedAt is short for a recent day, for example "today 18:40".
func arrivedAt(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	switch day := daysAgo(t, now); {
	case day == "today", day == "yesterday":
		return day + t.Format(" 15:04")
	case t.Year() == now.Year():
		return t.Format("2 Jan 15:04")
	}
	return t.Format("2 Jan 2006")
}

// entry is what the history keeps of an arrival in the inbox dir.
func entry(a receive.Arrival, dir string) history.Entry {
	e := history.Entry{Time: time.Now().Truncate(time.Second), Device: a.From.Name, Name: a.Name, Kind: history.File, Files: 1, Size: a.Size, Path: arrivalPath(a, dir)}
	if a.Folder {
		e.Kind, e.Files = history.Folder, a.Files
	}
	if a.Clipboard != "" {
		return clipboardEntry(e, a)
	}
	return e
}
