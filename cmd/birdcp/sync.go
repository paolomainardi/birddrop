package main

import (
	"bufio"
	"context"
	"crypto/rand"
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

	"github.com/paolomainardi/birdcp/internal/devices"
	"github.com/paolomainardi/birdcp/internal/receive"
	"github.com/paolomainardi/birdcp/internal/send"
	"github.com/paolomainardi/birdcp/internal/syncing"
	"github.com/paolomainardi/birdcp/internal/ui"
)

const syncSynopsis = `sync [list] [-json]                        what is in sync, and what waits for you
       birdcp sync [-wait <time>] <folder> <device>:     keep a folder the same on another device
       birdcp sync accept [options] [name] [folder]      accept a request
       birdcp sync decline <name>                        refuse a request
       birdcp sync ignore <folder> [pattern]...          leave files out, or show what is left out
       birdcp sync restore [options] [file]              bring back an old version of a file
       birdcp sync stop <folder>                         stop, and keep the files`

type syncOptions struct {
	json *bool
	wait *time.Duration
}

func syncFlags(fs *flag.FlagSet) syncOptions {
	return syncOptions{
		json: fs.Bool("json", false, "print the state as JSON, for scripts and agents"),
		wait: fs.Duration("wait", 0, "wait up to this `time` until the folder is in sync, for example 10m"),
	}
}

type acceptOptions struct {
	all, merge *bool
	from       *string
}

func acceptFlags(fs *flag.FlagSet) acceptOptions {
	return acceptOptions{
		all:   fs.Bool("all", false, "accept every request"),
		merge: fs.Bool("merge", false, "accept also when the folder here already has files"),
		from:  fromFlag(fs),
	}
}

func fromFlag(fs *flag.FlagSet) *string {
	return fs.String("from", "", "only requests from this `device`")
}

func runSync(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	store, err := syncing.DefaultStore()
	if err != nil {
		return err
	}
	// With a device at the end it is a folder, even one called "stop".
	if len(args) > 0 && !strings.HasSuffix(args[len(args)-1], ":") {
		switch args[0] {
		case "accept":
			return runSyncAccept(ctx, store, args[1:], stdin, stdout, stderr)
		case "decline":
			return runSyncDecline(store, args[1:], stdout, stderr)
		case "ignore":
			return runSyncIgnore(store, args[1:], stdout, stderr)
		case "stop":
			return runSyncStop(ctx, store, args[1:], stdout, stderr)
		case "restore":
			return runSyncRestore(ctx, store, args[1:], stdin, stdout, stderr)
		}
	}
	fs := newFlags(syncSynopsis, stderr)
	opts := syncFlags(fs)
	args, err = parseMixed(fs, args)
	if err != nil {
		return err
	}
	switch len(args) {
	case 0:
		return printSync(ctx, store, *opts.json, stdout)
	case 1:
		if args[0] == "list" {
			return printSync(ctx, store, *opts.json, stdout)
		}
		if device, ok := strings.CutSuffix(args[0], ":"); ok {
			printError(ui.New(stderr), fmt.Errorf("the folder is missing: run `birdcp sync <folder> %s:`", device))
		} else {
			printError(ui.New(stderr), fmt.Errorf("the device is missing: run `birdcp sync %s <device>:`", args[0]))
		}
		return errUsage
	case 2:
		if device, ok := strings.CutSuffix(args[1], ":"); ok && device != "" {
			return startSync(ctx, store, args[0], device, opts, stdout, stderr)
		}
	}
	fs.Usage()
	return errUsage
}

// startSync asks a device to sync a folder.
func startSync(ctx context.Context, store *syncing.Store, folder, device string, opts syncOptions, stdout, stderr io.Writer) error {
	snap, st, err := state(ctx)
	if err != nil {
		return err
	}
	d, err := findDevice(snap, device)
	if err != nil {
		return err
	}
	client, err := newClient(snap, st, d, receive.DefaultPort)
	if err != nil {
		return err
	}
	saved, err := store.Load()
	if err != nil {
		return err
	}
	known, again := saved.Find(folder)
	id, path := known.ID, known.Path
	if !again {
		if path, err = store.CheckFolder(folder); err != nil {
			return err
		}
		id = strings.ToLower(rand.Text()[:16])
	}
	if err := store.CheckService(); err != nil {
		return err
	}
	own, err := store.Prepare(ctx)
	if err != nil {
		return err
	}
	// Before the folder is read: this one can be off, or too old.
	if _, err := client.SyncState(ctx, id); err != nil {
		return err
	}
	out, errOut := ui.New(stdout), ui.New(stderr)
	stop := func() {}
	if errOut.Live {
		stop = errOut.Spin("Looking at the folder")
	}
	files, size, err := syncing.Contents(ctx, path)
	stop()
	if err != nil {
		return err
	}
	answer, err := client.AskSync(ctx, syncing.Request{
		ID: id, Name: filepath.Base(path), Dir: syncing.BelowHome(path), Files: files, Size: size,
		From: syncing.Peer{SyncthingID: own},
	})
	if missing, ok := errors.AsType[*syncing.MissingError](err); ok {
		missing.Device, missing.Install = d.Name, ui.Clean(missing.Install)
	}
	if errors.Is(err, syncing.ErrTooMany) {
		err = fmt.Errorf("%s has too many requests waiting: run `birdcp sync accept` or `birdcp sync decline` there", d.Name)
	}
	if err != nil {
		return err
	}
	if err := store.Share(id, path, syncing.Peer{Device: d.Name, SyncthingID: answer.SyncthingID}); err != nil {
		return err
	}
	name := out.Bold(filepath.Base(path))
	about := out.Dim("    " + contents(files, size))
	accepted := answer.State == syncing.Accepted
	if accepted {
		out.OK(name + " syncs with " + d.Name + about)
	} else {
		out.OK("Asked " + d.Name + " to sync " + name + about)
		out.Hint("on " + d.Name + ", run `birdcp sync accept`")
	}
	if *opts.wait == 0 && (!out.Live || !errOut.Live) {
		return nil
	}
	if *opts.wait > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *opts.wait)
		defer cancel()
	}
	return waitInSync(ctx, store, id, d.Name, *opts.wait > 0, out, errOut)
}

// waitInSync follows one folder until both devices have the same files.
func waitInSync(ctx context.Context, store *syncing.Store, id, device string, must bool, out, errOut *ui.UI) error {
	row, problem, err := followSync(ctx, store, id, device, errOut)
	switch {
	case ctx.Err() != nil && must:
		return errors.New("not in sync yet, it goes on in the background: run `birdcp sync list` to look")
	case ctx.Err() != nil:
		out.Line(out.Text("It goes on in the background. `birdcp sync list` shows how far it is."))
		return nil
	case err != nil:
		return err
	case problem != nil:
		return problem
	case row.State == syncing.InSync:
		out.OK(out.Bold(filepath.Base(row.Folder)) + " is in sync with " + device + out.Dim("    "+contents(row.Files, row.Size)))
		return nil
	}
	printSyncRows(errOut, []syncing.Status{row})
	return errFailed
}

// followSync shows what a folder is doing until it is in sync, or until the
// user has to do something here.
func followSync(ctx context.Context, store *syncing.Store, id, device string, errOut *ui.UI) (row syncing.Status, problem, err error) {
	bar := errOut.Bar("Syncing")
	stopSpin, spinning := func() {}, ""
	spin := func(text string) {
		if text == spinning {
			return
		}
		stopSpin()
		bar.Clear()
		stopSpin, spinning = func() {}, text
		if text != "" && errOut.Live {
			stopSpin = errOut.Spin(text)
		}
	}
	defer func() { spin(""); bar.Clear() }()
	ask := newAsker()
	scanned := false
	for {
		rows, problem, err := store.Status(ctx, ask.state, func(s syncing.Status) bool { return s.ID == id && s.Device == device })
		if err != nil || problem != nil || ctx.Err() != nil {
			return row, problem, err
		}
		if len(rows) == 0 {
			return row, nil, errors.New("this folder does not sync any more")
		}
		row = rows[0]
		again := time.Second
		if row.State == syncing.InSync && !scanned {
			// Look once more: a change of the last second may not be known yet.
			spin("Looking for changes")
			if scanned = store.Scan(ctx, id) == nil; scanned {
				continue
			}
			row.State = syncing.Starting
		}
		switch row.State {
		case syncing.InSync, syncing.NotShared, syncing.Problem:
			return row, nil, nil
		case syncing.Asked:
			spin("Waiting for you to accept on " + device + ". Ctrl+C keeps the request")
			again = 3 * time.Second
		case syncing.Offline:
			spin(device + " is offline. The sync goes on when it is back")
			again = 5 * time.Second
		case syncing.Starting:
			spin("Connecting to " + device)
		case syncing.Syncing:
			spin("")
			bar.Update("Sending", row.Size-row.Left, row.Size)
		}
		select {
		case <-ctx.Done():
			return row, nil, nil
		case <-time.After(again):
		}
	}
}

// asker asks other devices where a folder stands there. It keeps the
// connections, because each new one checks the device again.
type asker struct {
	mu      sync.Mutex
	clients map[string]*send.Client
}

func newAsker() *asker { return &asker{clients: map[string]*send.Client{}} }

func (a *asker) state(ctx context.Context, device, id string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	client, err := a.client(ctx, device)
	if err != nil {
		return "", err
	}
	return client.SyncState(ctx, id)
}

func (a *asker) client(ctx context.Context, device string) (*send.Client, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c, ok := a.clients[device]; ok {
		return c, nil
	}
	snap, err := loadSnapshot()
	if err != nil {
		return nil, err
	}
	st, err := recentStatus(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(snap.Devices, func(d devices.Device) bool { return d.Name == device })
	if i < 0 {
		return nil, errors.New("not in your device list")
	}
	c, err := newClient(snap, st, snap.Devices[i], receive.DefaultPort)
	if err == nil {
		a.clients[device] = c
	}
	return c, err
}

func contents(files int, size int64) string { return count(files, "file") + ", " + ui.Size(size) }

// settled is how old a request has to be before it can count as cancelled: the
// device that asks saves the folder only after the answer.
const settled = time.Minute

// currentRequests loads the state without the requests that were cancelled on
// the device that asked. One that does not answer keeps its requests.
func currentRequests(ctx context.Context, store *syncing.Store, ask syncing.AskDevice) (syncing.State, error) {
	st, err := store.Load()
	if err != nil {
		return st, err
	}
	cancelled := make([]bool, len(st.Requests))
	var wg sync.WaitGroup
	for i, r := range st.Requests {
		if time.Since(r.At) > settled {
			wg.Go(func() {
				state, err := ask(ctx, r.From.Device, r.ID)
				cancelled[i] = err == nil && state == syncing.Unknown
			})
		}
	}
	wg.Wait()
	if !slices.Contains(cancelled, true) {
		return st, nil
	}
	for i, r := range st.Requests {
		if cancelled[i] {
			if err := store.Decline(r); err != nil {
				return st, err
			}
		}
	}
	return store.Load()
}

type requestJSON struct {
	Name     string `json:"name"`
	From     string `json:"from"`
	Files    int    `json:"files"`
	Size     int64  `json:"size"`
	Folder   string `json:"folder"`
	HasFiles bool   `json:"folderHasFiles"`
	Fix      string `json:"fix"`
}

type syncJSON struct {
	// Problem stops every folder on this device.
	Problem  string           `json:"problem,omitempty"`
	Folders  []syncing.Status `json:"folders"`
	Requests []requestJSON    `json:"requests"`
}

func printSync(ctx context.Context, store *syncing.Store, asJSON bool, stdout io.Writer) error {
	ask := newAsker()
	st, err := currentRequests(ctx, store, ask.state)
	if err != nil {
		return err
	}
	rows, problem, err := store.Status(ctx, ask.state, nil)
	if err != nil {
		return err
	}
	waiting := offers(st)
	if asJSON {
		out := syncJSON{Folders: rows, Requests: []requestJSON{}}
		if out.Folders == nil {
			out.Folders = []syncing.Status{}
		}
		if problem != nil {
			out.Problem = problem.Error()
		}
		for _, o := range waiting {
			out.Requests = append(out.Requests, requestJSON{
				Name: o.Name, From: o.From.Device, Files: o.Files, Size: o.Size, Folder: o.target, HasFiles: o.hasFiles,
				Fix: "ask the user, then run `birdcp sync accept -from " + o.From.Device + " " + syncing.Quote(o.Name) + "`",
			})
		}
		if err := json.MarshalWrite(stdout, out, jsontext.WithIndent("  ")); err != nil {
			return err
		}
		_, err := fmt.Fprintln(stdout)
		return err
	}
	u := ui.New(stdout)
	if len(rows) == 0 && len(waiting) == 0 {
		u.Line("No folder is in sync yet.")
		u.Hint("run `birdcp sync <folder> <device>:` to keep a folder the same on another device")
		return nil
	}
	if problem != nil {
		printError(u, problem)
		u.Line()
	}
	printSyncRows(u, rows)
	if len(waiting) > 0 {
		if len(rows) > 0 {
			u.Line()
		}
		u.Line(u.Bold("Waiting for you"))
		printOffers(u, waiting)
		u.Hint("run `birdcp sync accept`")
	}
	return nil
}

func printSyncRows(u *ui.UI, rows []syncing.Status) {
	folders, names := 0, 0
	for _, r := range rows {
		folders, names = max(folders, len(shortDir(r.Folder))), max(names, len(r.Device))
	}
	for _, r := range rows {
		printSyncRow(u, r, min(folders, maxNameWidth), names)
	}
}

func printSyncRow(u *ui.UI, r syncing.Status, folders, names int) {
	folder := ui.Clean(shortDir(r.Folder))
	mark, text := u.Dim("○"), ""
	switch r.State {
	case syncing.InSync:
		mark, text = u.Green("✓"), "in sync"
	case syncing.Syncing:
		mark, text = u.Accent("↕"), fmt.Sprintf("syncing, %d%%, %s left", r.Percent, ui.Size(r.Left))
	case syncing.Asked:
		text = "waits for you on " + r.Device
	case syncing.Offline:
		text = "offline, goes on when it is back"
	case syncing.Starting:
		text = "connecting"
	case syncing.NotShared:
		mark, text = u.Yellow("!"), "declined or stopped on "+r.Device
	case syncing.Problem:
		mark, text = u.Yellow("!"), count(len(r.Problems), "problem")
	}
	u.Line(mark, " ", u.Bold(ui.Pad(folder, folders)), "  ", ui.Pad(r.Device, names), "  ", text)
	const shown = 5
	for i, p := range r.Problems {
		if i == shown {
			u.Line("    ", u.Dim(fmt.Sprintf("and %d more", len(r.Problems)-shown)))
			break
		}
		u.Line("    ", ui.Clean(p.File), u.Dim("  "+ui.Clean(p.Reason)))
	}
	if r.Fix != "" {
		u.Hint(r.Fix)
	}
}

// offer is a request, and what accepting it would do here.
type offer struct {
	syncing.Request
	target   string
	hasFiles bool
}

func offers(st syncing.State) []offer {
	home, _ := os.UserHomeDir()
	out := make([]offer, len(st.Requests))
	for i, r := range st.Requests {
		out[i] = newOffer(st, r, r.Target(home))
	}
	return out
}

// offersFrom keeps the requests of one device, or all when device is empty.
func offersFrom(st syncing.State, device string) []offer {
	device = strings.ToLower(strings.TrimSuffix(device, ":"))
	return slices.DeleteFunc(offers(st), func(o offer) bool { return device != "" && o.From.Device != device })
}

func newOffer(st syncing.State, r syncing.Request, target string) offer {
	if f, ok := st.Folder(r.ID); ok { // from one more device
		target = f.Path
	}
	has, err := syncing.HasFiles(target)
	return offer{Request: r, target: target, hasFiles: has || err != nil}
}

func printOffers(u *ui.UI, list []offer) {
	names, from, about := 0, 0, 0
	for _, o := range list {
		names, from, about = max(names, len(o.Name)), max(from, len(o.From.Device)), max(about, len(contents(o.Files, o.Size)))
	}
	names = min(names, maxNameWidth)
	for i, o := range list {
		where := u.Dim("→ ") + ui.Clean(shortDir(o.target))
		if o.hasFiles {
			where += "  " + u.Yellow("already has files")
		}
		u.Line(fmt.Sprintf("%2d  ", i+1), u.Bold(ui.Pad(ui.Clean(o.Name), names)), "  from ", ui.Pad(o.From.Device, from), "  ", ui.Pad(contents(o.Files, o.Size), about), "  ", where)
	}
}

func runSyncAccept(ctx context.Context, store *syncing.Store, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := newFlags("sync accept [options] [name] [folder]", stderr)
	opts := acceptFlags(fs)
	args, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(args) > 2 || *opts.all && len(args) > 0 {
		fs.Usage()
		return errUsage
	}
	st, err := currentRequests(ctx, store, newAsker().state)
	if err != nil {
		return err
	}
	list := offersFrom(st, *opts.from)
	out, errOut := ui.New(stdout), ui.New(stderr)
	if len(list) == 0 {
		out.Line("No request is waiting.")
		return nil
	}
	if _, err := syncing.Installed(ctx); err != nil {
		return err
	}
	if err := store.CheckService(); err != nil {
		return err
	}
	terminal := isTerminal(stdin) && out.Live
	in := bufio.NewReader(stdin)
	switch {
	case len(args) > 0:
		one, err := pickOffer(list, args[0])
		if err != nil {
			return err
		}
		if len(args) == 2 {
			if _, here := st.Folder(one.ID); here {
				return fmt.Errorf("%s is already here in %s: run `birdcp sync accept %s`", one.Name, one.target, syncing.Quote(one.Name))
			}
			dir, err := absPath(args[1])
			if err != nil {
				return err
			}
			one = newOffer(st, one.Request, dir)
		}
		list = []offer{one}
	case *opts.all:
	case !terminal:
		printOffers(errOut, list)
		printError(errOut, errors.New("say which one: run `birdcp sync accept <name>`"))
		return errUsage
	default:
		if list, err = chooseOffers(ctx, out, in, list); err != nil || len(list) == 0 {
			return err
		}
	}
	failed := false
	for _, o := range list {
		if err := acceptOne(ctx, store, o, *opts.merge, terminal, out, in); err != nil {
			failed = true
			printError(errOut, fmt.Errorf("%s: %w", ui.Clean(o.Name), err))
		}
	}
	if failed {
		return errFailed
	}
	return nil
}

func acceptOne(ctx context.Context, store *syncing.Store, o offer, merge, terminal bool, out *ui.UI, in *bufio.Reader) error {
	if free, err := syncing.FreeSpace(o.target); err == nil && o.Size > free {
		return fmt.Errorf("it needs %s and the disk has %s free", ui.Size(o.Size), ui.Size(free))
	}
	f, err := store.Accept(o.Request, o.target, merge)
	if errors.Is(err, syncing.ErrHasFiles) {
		where := ui.Clean(shortDir(o.target))
		if !terminal {
			return fmt.Errorf("%s already has files, and they would be mixed with the ones of %s: add -merge if that is right, or choose another folder", where, o.From.Device)
		}
		out.Warn(where + " already has files. They will be mixed with the ones of " + o.From.Device + ", on both devices.")
		answer, err := prompt(ctx, out, in, "Mix them? [y/N] ")
		if err != nil {
			return err
		}
		if !slices.Contains([]string{"y", "yes"}, strings.ToLower(answer)) {
			out.Line("Not accepted. The request stays.")
			out.Hint("run `birdcp sync accept " + syncing.Quote(o.Name) + " <folder>` to use another folder")
			return nil
		}
		return acceptOne(ctx, store, o, true, terminal, out, in)
	}
	if err != nil {
		return err
	}
	out.OK(out.Bold(ui.Clean(f.Name())) + " syncs with " + o.From.Device + " in " + ui.Clean(shortDir(f.Path)))
	return nil
}

func pickOffer(list []offer, name string) (offer, error) {
	var found []offer
	for _, o := range list {
		if o.Name == strings.TrimSuffix(name, "/") {
			found = append(found, o)
		}
	}
	switch len(found) {
	case 0:
		return offer{}, fmt.Errorf("no request is called %q: run `birdcp sync list` to see them", name)
	case 1:
		return found[0], nil
	}
	return offer{}, fmt.Errorf("%d requests are called %q: add -from <device>", len(found), name)
}

// chooseOffers asks which requests to accept.
func chooseOffers(ctx context.Context, out *ui.UI, in *bufio.Reader, list []offer) ([]offer, error) {
	printOffers(out, list)
	out.Line()
	out.Line(out.Dim("Changes and deletions go both ways. Removed files are kept for 30 days."))
	question := "Which ones? [all, 1 2, none] "
	if len(list) == 1 {
		question = "Sync it? [y/N] "
	}
	for {
		answer, err := prompt(ctx, out, in, question)
		if err != nil {
			return nil, err
		}
		if chosen, ok := parseChoice(answer, list); ok {
			if len(chosen) == 0 {
				out.Line("Nothing accepted. The requests stay.")
				out.Hint("run `birdcp sync decline <name>` to refuse one")
			}
			return chosen, nil
		}
		if len(list) == 1 {
			out.Warn("Answer y or n.")
		} else {
			out.Warn("Write numbers from the list, for example 1 2.")
		}
	}
}

func parseChoice(answer string, list []offer) ([]offer, bool) {
	switch strings.ToLower(answer) {
	case "", "none", "n", "no":
		return nil, true
	case "all":
		return list, true
	case "y", "yes":
		return list, len(list) == 1
	}
	var out []offer
	picked := map[int]bool{}
	for word := range strings.FieldsFuncSeq(answer, func(r rune) bool { return r == ' ' || r == ',' }) {
		n, err := strconv.Atoi(word)
		if err != nil || n < 1 || n > len(list) {
			return nil, false
		}
		if !picked[n] {
			picked[n] = true
			out = append(out, list[n-1])
		}
	}
	return out, len(out) > 0
}

// prompt reads one line, and gives up when the user presses Ctrl+C. The end of
// the input is a no.
func prompt(ctx context.Context, out *ui.UI, in *bufio.Reader, question string) (string, error) {
	out.Print(question)
	got := make(chan string, 1)
	go func() {
		text, _ := in.ReadString('\n')
		got <- text
	}()
	select {
	case <-ctx.Done():
		out.Line()
		return "", errors.New("stopped")
	case text := <-got:
		if text == "" { // the end of the input
			out.Line()
			return "n", nil
		}
		return strings.TrimSpace(text), nil
	}
}

func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	return ok && ui.IsTerminal(f)
}

func runSyncDecline(store *syncing.Store, args []string, stdout, stderr io.Writer) error {
	fs := newFlags("sync decline [-from <device>] <name>", stderr)
	from := fromFlag(fs)
	args, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(args) != 1 {
		fs.Usage()
		return errUsage
	}
	st, err := store.Load()
	if err != nil {
		return err
	}
	list := offersFrom(st, *from)
	one, err := pickOffer(list, args[0])
	if err != nil {
		return err
	}
	if err := store.Decline(one.Request); err != nil {
		return err
	}
	ui.New(stdout).OK("Declined " + ui.Clean(one.Name) + " from " + one.From.Device)
	return nil
}

func runSyncStop(ctx context.Context, store *syncing.Store, args []string, stdout, stderr io.Writer) error {
	fs := newFlags("sync stop <folder>", stderr)
	args, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(args) != 1 {
		fs.Usage()
		return errUsage
	}
	st, err := store.Load()
	if err != nil {
		return err
	}
	f, err := st.Lookup(args[0])
	if err != nil {
		return err
	}
	if err := store.Stop(ctx, f.ID, ""); err != nil {
		return err
	}
	u := ui.New(stdout)
	u.OK("Stopped " + u.Bold(ui.Clean(f.Name())) + ". Your files stay on every device.")
	return nil
}
