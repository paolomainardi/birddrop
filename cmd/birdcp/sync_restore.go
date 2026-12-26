package main

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/paolomainardi/birdcp/internal/syncing"
	"github.com/paolomainardi/birdcp/internal/ui"
)

type restoreOptions struct {
	version      *string
	latest, json *bool
}

func restoreFlags(fs *flag.FlagSet) restoreOptions {
	return restoreOptions{
		version: fs.String("version", "", "restore this `version`, as -json and the list show it"),
		latest:  fs.Bool("latest", false, "restore the version that was replaced last"),
		json:    fs.Bool("json", false, "print the versions as JSON and restore nothing"),
	}
}

const (
	// maxKept is how many files a list shows: the newest are the likely ones.
	maxKept     = 20
	maxKeptJSON = 500
)

func runSyncRestore(ctx context.Context, store *syncing.Store, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := newFlags("sync restore [-json] [folder]                  list the files that can come back\n"+
		"       birdcp sync restore [-latest | -version <version>] <file>", stderr)
	opts := restoreFlags(fs)
	args, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	choice := *opts.latest || *opts.version != ""
	if len(args) > 1 || choice && (len(args) == 0 || *opts.json) || *opts.latest && *opts.version != "" {
		fs.Usage()
		return errUsage
	}
	st, err := store.Load()
	if err != nil {
		return err
	}
	out, errOut := ui.New(stdout), ui.New(stderr)
	if len(args) == 0 {
		list, err := allKept(ctx, store, st.Folders, errOut)
		if err != nil {
			return err
		}
		if *opts.json {
			return printKeptJSON(stdout, list)
		}
		printKept(out, list)
		if len(list) > 0 {
			out.Hint("run `birdcp sync restore <file>` to choose a version")
		}
		return nil
	}
	file, list, err := findKept(ctx, store, st, args[0], errOut)
	if err != nil {
		return err
	}
	if file == nil { // a folder
		if *opts.json {
			return printKeptJSON(stdout, list)
		}
		if choice {
			printError(errOut, fmt.Errorf("nothing was restored, because a folder comes back one file at a time: run `birdcp sync restore %s` to see its files", syncing.Quote(args[0])))
			return errUsage
		}
		printKept(out, list)
		if len(list) > 0 {
			out.Hint("a folder comes back one file at a time: run `birdcp sync restore <file>` to choose a version")
		}
		return nil
	}
	if choice {
		return restore(ctx, store, *file, *opts.version, out)
	}
	others := askOthers(ctx, *file)
	if *opts.json {
		return printVersionsJSON(stdout, *file, others)
	}
	if len(file.Versions) == 0 {
		return noVersions(errOut, *file, others)
	}
	if !isTerminal(stdin) || !out.Live {
		printVersions(errOut, *file, others)
		printError(errOut, fmt.Errorf("say which one: run `birdcp sync restore -version <version> %s`, or use -latest", syncing.Quote(file.Path())))
		return errUsage
	}
	printVersions(out, *file, others)
	v, err := chooseVersion(ctx, out, bufio.NewReader(stdin), file.Versions)
	if err != nil || v == "" {
		return err
	}
	return restore(ctx, store, *file, v, out)
}

// allKept lists the old versions of several folders. One that cannot be read
// does not hide the others.
func allKept(ctx context.Context, store *syncing.Store, folders []syncing.Folder, errOut *ui.UI) ([]syncing.Kept, error) {
	var out []syncing.Kept
	var failed []error
	for _, f := range folders {
		list, err := store.Versions(ctx, f)
		if err != nil {
			failed = append(failed, err)
			continue
		}
		out = append(out, list...)
	}
	if len(failed) > 0 && len(failed) == len(folders) {
		return nil, failed[0]
	}
	for _, err := range failed {
		printError(errOut, err)
	}
	syncing.SortKept(out)
	return out, nil
}

// findKept returns the file the user means with its versions, or the files
// below it when it is a folder.
func findKept(ctx context.Context, store *syncing.Store, st syncing.State, arg string, errOut *ui.UI) (*syncing.Kept, []syncing.Kept, error) {
	folder, name, ok := st.Locate(arg)
	if !ok {
		return findByName(ctx, store, st, arg, errOut)
	}
	list, err := store.Versions(ctx, folder)
	if err != nil {
		return nil, nil, err
	}
	if name == "." {
		return nil, list, nil
	}
	if !syncing.ValidPath(name) {
		return nil, nil, fmt.Errorf("%s is where sync keeps its own files: run `birdcp sync restore %s` to see what can come back", ui.Clean(arg), syncing.Quote(folder.Path))
	}
	if i := slices.IndexFunc(list, func(k syncing.Kept) bool { return k.Name == name }); i >= 0 {
		return &list[i], nil, nil
	}
	below := slices.DeleteFunc(list, func(k syncing.Kept) bool { return !strings.HasPrefix(k.Name, name+"/") })
	file := syncing.Kept{Folder: folder, Name: name}
	if info, err := os.Lstat(file.Path()); len(below) > 0 || err == nil && info.IsDir() {
		return nil, below, nil
	}
	return &file, nil, nil
}

// findByName takes the path below a synced folder, from any directory. Another
// device shows it, because it does not know where the folder is here.
func findByName(ctx context.Context, store *syncing.Store, st syncing.State, arg string, errOut *ui.UI) (*syncing.Kept, []syncing.Kept, error) {
	name := filepath.ToSlash(filepath.Clean(arg))
	var found []syncing.Kept
	if syncing.ValidPath(name) {
		list, err := allKept(ctx, store, st.Folders, errOut)
		if err != nil {
			return nil, nil, err
		}
		found = slices.DeleteFunc(list, func(k syncing.Kept) bool { return k.Name != name })
	}
	switch len(found) {
	case 0:
		return nil, nil, fmt.Errorf("%s is not in a synced folder: run `birdcp sync restore` to see the files that can come back", ui.Clean(arg))
	case 1:
		return &found[0], nil, nil
	}
	return nil, nil, fmt.Errorf("%d synced folders have old versions of %s: run `birdcp sync restore` and use the whole path", len(found), ui.Clean(arg))
}

// restore brings back the version with an ID, or the newest one without.
func restore(ctx context.Context, store *syncing.Store, k syncing.Kept, id string, out *ui.UI) error {
	i := 0
	if id != "" {
		i = slices.IndexFunc(k.Versions, func(v syncing.Version) bool { return v.ID == id })
	}
	quoted := syncing.Quote(k.Path())
	if i < 0 || len(k.Versions) == 0 {
		return fmt.Errorf("this version of %s is not here: run `birdcp sync restore -json %s` to see the ones that are", ui.Clean(k.Name), quoted)
	}
	undo, err := store.Restore(ctx, k, k.Versions[i])
	if err != nil {
		return errors.New(ui.Clean(err.Error()))
	}
	out.OK(out.Bold(ui.Clean(shortDir(k.Path()))) + " is back as it was saved on " + when(k.Versions[i].Saved))
	if undo != "" {
		out.Hint("the file that was there is kept. To go back, run `birdcp sync restore -version " + undo + " " + ui.Clean(quoted) + "`")
	}
	return nil
}

func when(t time.Time) string { return t.Local().Format("2006-01-02 15:04:05") }

func chooseVersion(ctx context.Context, out *ui.UI, in *bufio.Reader, list []syncing.Version) (id string, err error) {
	out.Line()
	out.Line(out.Dim("It comes back on every device. The file that is there now is kept too."))
	question := "Which one comes back? [1 = the newest, n = none] "
	if len(list) == 1 {
		question = "Restore it? [Y/n] "
	}
	for {
		answer, err := prompt(ctx, out, in, question)
		if err != nil {
			return "", err
		}
		switch answer = strings.ToLower(answer); answer {
		case "n", "no", "none":
			out.Line("Nothing was restored.")
			return "", nil
		case "":
			return list[0].ID, nil
		case "y", "yes":
			if len(list) == 1 {
				return list[0].ID, nil
			}
		}
		if n, err := strconv.Atoi(answer); err == nil && n >= 1 && n <= len(list) {
			return list[n-1].ID, nil
		}
		out.Warn("Write one number from the list, or n.")
	}
}

// elsewhere is what another device says about the versions of a file.
type elsewhere struct {
	Device   string      `json:"device"`
	Replaced []time.Time `json:"replaced"`
	// Problem is why the device did not say.
	Problem string `json:"problem,omitempty"`
	Fix     string `json:"fix,omitempty"`
	err     error
}

// askOthers asks the devices that sync a folder for versions of a file. A
// device keeps the ones it replaced for another, so they can be there only.
func askOthers(ctx context.Context, k syncing.Kept) []elsewhere {
	ask := newAsker()
	out := make([]elsewhere, len(k.Folder.Peers))
	var wg sync.WaitGroup
	for i, p := range k.Folder.Peers {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			o := elsewhere{Device: p.Device, Replaced: []time.Time{}}
			client, err := ask.client(ctx, p.Device)
			if err == nil {
				var times []time.Time
				if times, err = client.SyncVersions(ctx, k.Folder.ID, k.Name); times != nil {
					o.Replaced = times
				}
			}
			switch {
			case errors.Is(err, context.DeadlineExceeded):
				err = errors.New("the other device does not answer: check that it is on")
			case err == nil && len(o.Replaced) > 0:
				o.Fix = "on " + p.Device + ", run `birdcp sync restore " + syncing.Quote(k.Name) + "`"
			}
			if o.err = err; err != nil {
				o.Problem = ui.Clean(err.Error())
			}
			out[i] = o
		})
	}
	wg.Wait()
	return out
}

func printOthers(u *ui.UI, others []elsewhere) {
	for _, o := range others {
		if len(o.Replaced) > 0 {
			u.Line(o.Device + " keeps " + count(len(o.Replaced), "version") + ", the last one replaced on " + when(o.Replaced[0]))
			u.Hint(ui.Clean(o.Fix))
		}
	}
}

// noVersions says where to look for a file that has no version here.
func noVersions(u *ui.UI, k syncing.Kept, others []elsewhere) error {
	u.Fail("no old version of " + ui.Clean(shortDir(k.Path())) + " is on this device")
	printOthers(u, others)
	found := false
	for _, o := range others {
		found = found || len(o.Replaced) > 0
		if o.err != nil {
			problem, hint, ok := splitHint(o.err)
			u.Warn("could not ask " + o.Device + ": " + ui.Clean(problem))
			if ok {
				u.Hint(ui.Clean(hint))
			}
		}
	}
	if found {
		u.Line("What you restore there comes back here too.")
	} else {
		u.Hint("a device keeps a file for 30 days when another device changes or deletes it. `birdcp sync restore` lists the ones here")
	}
	return errFailed
}

func printVersions(u *ui.UI, k syncing.Kept, others []elsewhere) {
	u.Line(u.Bold(ui.Clean(shortDir(k.Path()))))
	now := "deleted"
	if info, err := os.Lstat(k.Path()); err == nil {
		now = "saved " + when(info.ModTime()) + "  " + ui.Size(info.Size())
	}
	u.Line("now  ", u.Dim(now))
	for i, v := range k.Versions {
		about := "  replaced " + when(v.Replaced)
		if !u.Live { // a script chooses by it, a person by the number
			about += "  version " + v.ID
		}
		u.Line(fmt.Sprintf("%3d  ", i+1), "saved ", when(v.Saved), "  ", ui.Pad(ui.Size(v.Size), 8), u.Dim(about))
	}
	printOthers(u, others)
}

func printKept(u *ui.UI, list []syncing.Kept) {
	if len(list) == 0 {
		u.Line("No old version is on this device.")
		u.Hint("a device keeps a file for 30 days when another device changes or deletes it. For your own changes, run `birdcp sync restore` on the other device")
		return
	}
	for _, k := range list[:min(len(list), maxKept)] {
		what := "changed"
		if gone(k) {
			what = "deleted"
		}
		u.Line(what, " ", when(k.Versions[0].Replaced), "  ", u.Bold(ui.Clean(shortDir(k.Path()))), u.Dim("  "+count(len(k.Versions), "version")))
	}
	if more := len(list) - maxKept; more > 0 {
		u.Line(u.Dim(fmt.Sprintf("and %d more. `birdcp sync restore <folder>` shows only the ones in a folder", more)))
	}
}

func gone(k syncing.Kept) bool {
	_, err := os.Lstat(k.Path())
	return errors.Is(err, os.ErrNotExist)
}

type keptJSON struct {
	File    string `json:"file"`
	Folder  string `json:"folder"`
	Deleted bool   `json:"deleted"`
	// Versions are the ones on this device, the newest first.
	Versions []syncing.Version `json:"versions"`
	// Others is set only for one file.
	Others []elsewhere `json:"others,omitempty"`
}

func newKeptJSON(k syncing.Kept) keptJSON {
	if k.Versions == nil {
		k.Versions = []syncing.Version{}
	}
	return keptJSON{File: k.Path(), Folder: k.Folder.Path, Deleted: gone(k), Versions: k.Versions}
}

func printVersionsJSON(w io.Writer, k syncing.Kept, others []elsewhere) error {
	out := newKeptJSON(k)
	out.Others = others
	return printJSON(w, out)
}

func printKeptJSON(w io.Writer, list []syncing.Kept) error {
	out := struct {
		Files []keptJSON `json:"files"`
		// More is how many older files the list leaves out.
		More int `json:"more"`
	}{Files: []keptJSON{}, More: max(0, len(list)-maxKeptJSON)}
	for _, k := range list[:min(len(list), maxKeptJSON)] {
		out.Files = append(out.Files, newKeptJSON(k))
	}
	return printJSON(w, out)
}

func printJSON(w io.Writer, v any) error {
	if err := json.MarshalWrite(w, v, jsontext.WithIndent("  ")); err != nil {
		return err
	}
	_, err := fmt.Fprintln(w)
	return err
}
