// Command birdcp sends files between a user's own NetBird devices.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/paolomainardi/birdcp/internal/bind"
	"github.com/paolomainardi/birdcp/internal/clipboard"
	"github.com/paolomainardi/birdcp/internal/devices"
	"github.com/paolomainardi/birdcp/internal/filemenu"
	"github.com/paolomainardi/birdcp/internal/history"
	"github.com/paolomainardi/birdcp/internal/inbox"
	"github.com/paolomainardi/birdcp/internal/login"
	"github.com/paolomainardi/birdcp/internal/netbird"
	"github.com/paolomainardi/birdcp/internal/notify"
	"github.com/paolomainardi/birdcp/internal/receive"
	"github.com/paolomainardi/birdcp/internal/send"
	"github.com/paolomainardi/birdcp/internal/service"
	"github.com/paolomainardi/birdcp/internal/syncing"
	"github.com/paolomainardi/birdcp/internal/ui"
	"github.com/paolomainardi/birdcp/internal/update"
)

// version is set by the release build.
var version = ""

type commandHelp struct{ name, args, text string }

var commandList = []commandHelp{
	{"status", "", "say whether this device is signed in and ready"},
	{"devices", "", "list your devices and which are ready"},
	{"login", "", "sign in and save the list of your devices"},
	{"clip", "<device>:", "put this clipboard on another device"},
	{"history", "[<device>:]", "show what this device received"},
	{"sync", "<folder> <device>:", "keep a folder the same on another device"},
	{"receive", "", "receive files until stopped"},
	{"service", "install|uninstall", "receive files in the background"},
	{"completion", "bash|fish|zsh", "print the completion script of a shell"},
	{"skill", "[install]", "print or install the skill for AI agents"},
	{"version", "", "print the version"},
}

func printHelp(w io.Writer) {
	u := ui.New(w)
	u.Line(u.Bold("birdcp"), " copies files between your own NetBird devices.")
	u.Line()
	u.Line(u.Bold("Copy"))
	u.Line("  ", u.Accent("birdcp"), " ", u.Dim("[-r] <file>... <device>:..."))
	u.Line()
	u.Line("  birdcp photo.png desktop:         one file")
	u.Line("  birdcp *.pdf notes.txt desk:      many files, and a part of the device name")
	u.Line("  birdcp -r photos 100.90.1.3:      a folder, and a NetBird address")
	u.Line("  birdcp photo.png desktop: laptop: several devices, or all: for every one")
	u.Line("  ls | birdcp - desktop:list.txt    the output of a command")
	u.Line()
	u.Line(u.Bold("Commands"))
	for _, c := range commandList {
		pad := strings.Repeat(" ", 32-len(c.name)-len(c.args))
		u.Line("  ", u.Accent(c.name), " ", u.Dim(c.args), pad, c.text)
	}
	u.Line()
	u.Line(u.Bold("Start here"), ", on each device")
	u.Line("  birdcp login")
	u.Line("  birdcp service install")
	u.Line()
	u.Line(u.Text("Run `birdcp <command> -h` for the options of a command."))
}

// These errors mean the message was already printed.
var (
	errUsage  = errors.New("usage")
	errFailed = errors.New("failed")
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.Cause(ctx))) {
		err = errors.New("stopped")
	}
	stop()
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
	case errors.Is(err, errUsage):
		os.Exit(2)
	case errors.Is(err, errFailed):
		os.Exit(1)
	default:
		printError(ui.New(os.Stderr), err)
		os.Exit(1)
	}
}

// printError shows an error. The text after ": run" or ": see" is the way out,
// so it gets its own line.
func printError(u *ui.UI, err error) {
	problem, hint, ok := splitHint(err)
	u.Fail(problem)
	if ok {
		u.Hint(hint)
	}
}

// splitHint separates a problem from the way out.
func splitHint(err error) (problem, hint string, ok bool) {
	if err == nil {
		return "", "", false
	}
	var known interface{ Hint() (problem, hint string) }
	if errors.As(err, &known) {
		problem, hint = known.Hint()
		return problem, hint, true
	}
	text := err.Error()
	for _, sep := range []string{": run ", ": see "} {
		if problem, hint, ok := strings.CutLast(text, sep); ok {
			return problem, strings.TrimPrefix(sep, ": ") + hint, true
		}
	}
	return text, "", false
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printHelp(stderr)
		return errUsage
	}
	// First: the words being completed can look like a whole copy command.
	if args[0] == "__complete" {
		return runComplete(args[1:], stdout)
	}
	if args[0] == filemenu.Command {
		runMenuSend(ctx, args[1:])
		return nil
	}
	// It also has a device at the end. A file called "sync" is "./sync".
	if args[0] == "sync" {
		return runSync(ctx, args[1:], os.Stdin, stdout, stderr)
	}
	if args[0] == "clip" {
		return runClip(ctx, args[1:], stdout, stderr)
	}
	// A device at the end of it is a filter.
	if args[0] == "history" {
		return runHistory(args[1:], stdout, stderr)
	}
	// A device at the end makes it a copy, even of a file called "devices".
	if strings.HasSuffix(args[len(args)-1], ":") {
		return runCopy(ctx, args, os.Stdin, stdout, stderr)
	}
	all := args
	name, args := args[0], args[1:]
	switch name {
	case "login":
		return runLogin(ctx, args, stdout, stderr)
	case "devices", "peers":
		return runDevices(ctx, args, stdout, stderr)
	case "status":
		return runStatus(ctx, args, stdout, stderr)
	case "receive":
		return runReceive(ctx, args, stderr)
	case "service":
		return runService(ctx, args, stdout, stderr)
	case "completion":
		return runCompletion(args, stdout, stderr)
	case "skill":
		return runSkill(args, stdout, stderr)
	case "version", "-version", "--version":
		fmt.Fprintln(stdout, "birdcp", buildVersion())
		announceUpdate(ctx, stdout, stderr)
		return nil
	case "help", "-h", "-help", "--help":
		printHelp(stdout)
		return nil
	}
	return runCopy(ctx, all, os.Stdin, stdout, stderr)
}

func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "dev"
}

// newFlags returns a flag set whose help shows how to call the command.
func newFlags(synopsis string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("birdcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "Usage: birdcp %s\n", synopsis)
		fs.PrintDefaults()
	}
	return fs
}

// parse reads the flags and checks the number of arguments. A negative
// maximum means no limit.
func parse(fs *flag.FlagSet, args []string, minArgs, maxArgs int) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return errUsage
	}
	if fs.NArg() < minArgs || (maxArgs >= 0 && fs.NArg() > maxArgs) {
		fs.Usage()
		return errUsage
	}
	return nil
}

func recursiveFlag(fs *flag.FlagSet) *bool {
	return fs.Bool("r", false, "send folders with everything in them")
}

// parseMixed accepts flags before, between and after the arguments, as cp
// does. Everything after "--" is an argument.
func parseMixed(fs *flag.FlagSet, args []string) ([]string, error) {
	var out []string
	for {
		if err := parse(fs, args, 0, -1); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if read := len(args) - len(rest); read > 0 && args[read-1] == "--" {
			return append(out, rest...), nil
		}
		if len(rest) == 0 {
			return out, nil
		}
		out, args = append(out, rest[0]), rest[1:]
	}
}

func portFlag(fs *flag.FlagSet) *uint16 {
	port := new(uint16(receive.DefaultPort))
	fs.Func("port", fmt.Sprintf("TCP `port` of the receiver (default %d)", receive.DefaultPort), func(s string) error {
		n, err := strconv.ParseUint(s, 10, 16)
		if err != nil || n == 0 {
			return errors.New("want a number from 1 to 65535")
		}
		*port = uint16(n)
		return nil
	})
	return port
}

func loginFlags(fs *flag.FlagSet) (issuer, clientID *string) {
	return fs.String("issuer", "", "OpenID Connect issuer (default: the one built into your NetBird server)"),
		fs.String("client-id", login.DefaultClientID, "OAuth client ID with device sign-in enabled")
}

func runLogin(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlags("login [options]", stderr)
	issuer, clientID := loginFlags(fs)
	if err := parse(fs, args, 0, 0); err != nil {
		return err
	}
	path, err := devices.DefaultPath()
	if err != nil {
		return err
	}
	st, err := netbird.Read(ctx)
	if err != nil {
		return err
	}
	u := ui.New(stdout)
	before, _ := loadSnapshot()
	if before != nil && checkSignIn(before, st) != nil {
		before = nil // for another network, or without this device
	}
	if before != nil {
		u.Line("You are signed in as ", u.Bold(ui.Clean(before.Owner)), ". Signing in again updates the list of your devices.")
		u.Line()
	}
	stop := func() {}
	snap, err := login.Run(ctx, st, login.Options{
		Issuer:   *issuer,
		ClientID: *clientID,
		Prompt: func(link, code string) {
			u.Line("Open this link in a browser, on any device:")
			u.Line()
			u.Line("  ", u.Accent(link))
			if code != "" {
				u.Line("  Code: ", u.Bold(code))
			}
			u.Line()
			stop = u.Spin("Waiting for you to sign in")
		},
	})
	stop()
	if ctx.Err() != nil {
		return stoppedLogin(before)
	}
	if err != nil {
		return err
	}
	if err := snap.Save(path); err != nil {
		return err
	}
	u.OK("Signed in as " + u.Bold(ui.Clean(snap.Owner)))
	u.Line()
	return printDevices(ctx, u, snap, st, receive.DefaultPort)
}

func runDevices(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlags("devices [options]", stderr)
	port := portFlag(fs)
	if err := parse(fs, args, 0, 0); err != nil {
		return err
	}
	snap, st, err := state(ctx)
	if err != nil {
		return err
	}
	defer announceUpdate(ctx, stdout, stderr)
	return printDevices(ctx, ui.New(stdout), snap, st, *port)
}

func printDevices(ctx context.Context, u *ui.UI, snap *devices.Snapshot, st *netbird.Status, port uint16) error {
	states, err := deviceStates(ctx, snap, st, port)
	if err != nil {
		return err
	}
	width := 0
	for _, d := range snap.Devices {
		width = max(width, len(d.Name))
	}
	for i, d := range snap.Devices {
		name, text := ui.Pad(d.Name, width), states[i].text
		switch states[i].kind {
		case away:
			u.Line(u.Dim("○"), " ", u.Dim(name+"  "+text))
		case online:
			u.Line(u.Yellow("●"), " ", u.Bold(name), "  ", text)
		case ready:
			u.Line(u.Green("●"), " ", u.Bold(name), "  ", u.Green(text))
		case thisDevice:
			u.Line(u.Accent("●"), " ", u.Bold(name), "  ", text)
		}
	}
	return nil
}

// isPhone reads the OS as NetBird writes it, for example "iOS 18.1".
func isPhone(system string) bool {
	system = strings.ToLower(system)
	return strings.HasPrefix(system, "ios") || strings.HasPrefix(system, "ipados") || strings.HasPrefix(system, "android")
}

// probe opens and closes a connection to see whether a receiver is there.
func probe(ctx context.Context, local netip.Addr, addr netip.AddrPort) error {
	conn, err := (&net.Dialer{Timeout: 2 * time.Second, Control: bind.To(local)}).DialContext(ctx, "tcp", addr.String())
	if err != nil {
		return err
	}
	return conn.Close()
}

func runCopy(ctx context.Context, args []string, stdin *os.File, stdout, stderr io.Writer) error {
	fs := newFlags("[options] <file>... <device>:...", stderr)
	port := portFlag(fs)
	recursive := recursiveFlag(fs)
	args, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		fs.Usage()
		return errUsage
	}
	files, names := parcel{recursive: *recursive}, []string(nil)
	piped := slices.Contains(args, pipedInput)
	if piped {
		var name string
		names, name, err = splitPiped(args)
		files.paths = []string{name}
		if err == nil && ui.IsTerminal(stdin) {
			err = fmt.Errorf("there is no output to read: run `<command> | birdcp %s`", strings.Join(args, " "))
		}
	} else {
		files.paths, names, err = splitTargets(args)
	}
	if err != nil {
		printError(ui.New(stderr), err)
		return errUsage
	}
	snap, st, err := state(ctx)
	if err != nil {
		return err
	}
	if !piped {
		if err := checkPaths(snap, files.paths); err != nil {
			printError(ui.New(stderr), err)
			return errUsage
		}
	}
	to, skipped, err := findTargets(ctx, snap, st, names, *port)
	for _, s := range skipped {
		ui.New(stdout).Warn("Skipped " + s)
	}
	if err != nil {
		return err
	}
	if piped {
		if files.piped, err = readPiped(ctx, stdin, files.paths[0], ui.New(stderr)); err != nil {
			return err
		}
		defer files.piped.Close()
	}
	defer announceUpdate(ctx, stdout, stderr)
	return sendToEach(ctx, to, files, stdout, stderr)
}

// findDevice returns the only device a name can mean.
func findDevice(snap *devices.Snapshot, name string) (devices.Device, error) {
	found := snap.Find(name)
	switch len(found) {
	case 0:
		return devices.Device{}, fmt.Errorf("none of your devices is %q: run `birdcp devices` to list them, or `birdcp login` if it is new", name)
	case 1:
		return found[0], nil
	}
	names := make([]string, len(found))
	for i, d := range found {
		names[i] = d.Name
	}
	return devices.Device{}, fmt.Errorf("%q matches %d devices: %s", name, len(names), strings.Join(names, ", "))
}

// newClient checks that d can receive from this device.
func newClient(snap *devices.Snapshot, st *netbird.Status, d devices.Device, port uint16) (*send.Client, error) {
	local, err := st.LocalAddr()
	if err != nil {
		return nil, err
	}
	if d.IP == local {
		return nil, fmt.Errorf("%s is this device", d.Name)
	}
	if err := snap.Verify(st, d); err != nil {
		return nil, err
	}
	return send.New(send.Route{
		To:   netip.AddrPortFrom(d.IP, port),
		From: local,
		Verify: func(ctx context.Context) error {
			now, err := readStatus(ctx)
			if err != nil {
				return err
			}
			return snap.Verify(now, d)
		},
	}), nil
}

const maxNameWidth = 40

// parcel is what one command sends.
type parcel struct {
	paths     []string
	recursive bool
	// piped is the content of the only path, which is then just a name.
	piped *os.File
}

func (p parcel) shown(path string) string {
	if p.piped != nil {
		return path
	}
	return shownName(path)
}

func (p parcel) send(ctx context.Context, client *send.Client, path string, progress send.Progress, problem send.Problem) (sent send.Sent, extra string, err error) {
	if p.piped != nil {
		sent, err = client.Content(ctx, p.piped, path, progress)
		if errors.Is(err, send.ErrLost) { // there is no file to copy again
			err = errors.New("the connection was lost: run the command again")
		}
		return sent, "", err
	}
	return sendOne(ctx, client, path, p.recursive, progress, problem)
}

func sendAll(ctx context.Context, to target, files parcel, out, errOut *ui.UI) error {
	width := 0
	for _, path := range files.paths {
		width = min(max(width, utf8.RuneCountInString(files.shown(path))), maxNameWidth)
	}
	out.Line(out.Dim("To "), out.Bold(to.name))
	failed, unreachable, dir := false, false, ""
	for _, path := range files.paths {
		name := ui.Pad(ui.Clean(files.shown(path)), width)
		if unreachable {
			errOut.Fail(name + "  not sent")
			continue
		}
		bar := errOut.Bar(name)
		start := time.Now()
		partial := false
		fileCtx, giveUp := context.WithCancel(ctx)
		sent, extra, err := files.send(fileCtx, to.client, path, bar.Update, func(file string, err error) {
			bar.Clear()
			failed, partial = true, true
			if to.giveUp && send.Unreachable(err) {
				unreachable = true
				giveUp() // the other files of this folder would wait too
			}
			printError(errOut, fmt.Errorf("%s  %w", ui.Clean(filepath.Join(shownName(path), file)), err))
		})
		bar.Clear()
		if fileCtx.Err() != nil {
			err = nil // already printed
		}
		giveUp()
		if ctx.Err() != nil {
			if files.piped != nil {
				return errors.New("stopped before the whole file was sent: run the command again")
			}
			return errors.New("stopped: copy the unfinished file again to continue it")
		}
		if err != nil {
			failed = true
			unreachable = to.giveUp && send.Unreachable(err)
			printError(errOut, fmt.Errorf("%s  %w", name, err))
			continue
		}
		dir = sent.Dir
		detail := fmt.Sprintf("  %9s", ui.Size(sent.Size))
		detail += extra
		if sent.Resumed > 0 {
			detail += "  continued from " + ui.Size(sent.Resumed)
		}
		if took := time.Since(start); took > time.Second {
			detail += "  in " + took.Round(time.Second).String()
		}
		if sent.Name != strings.TrimSuffix(files.shown(path), "/") {
			detail += "  saved as " + ui.Clean(sent.Name)
		}
		if partial {
			out.Warn(name + out.Dim(detail+"  incomplete"))
			continue
		}
		out.OK(name + out.Dim(detail))
	}
	if dir != "" {
		out.Line(out.Dim("In "), ui.Clean(dir))
	}
	if failed {
		return errFailed
	}
	return nil
}

// sendOne sends a file, or a folder when recursive is set. extra describes
// the contents of a folder.
func sendOne(ctx context.Context, client *send.Client, path string, recursive bool, progress send.Progress, problem send.Problem) (sent send.Sent, extra string, err error) {
	if info, statErr := os.Stat(path); statErr != nil || !info.IsDir() || !recursive {
		sent, err = client.File(ctx, path, progress)
		return sent, "", err
	}
	dir, err := client.Dir(ctx, path, progress, problem)
	extra = "  " + count(dir.Files, "file")
	if dir.Skipped > 0 {
		extra += ", " + count(dir.Skipped, "link") + " skipped"
	}
	return dir.Sent, extra, err
}

func count(n int, thing string) string {
	if n == 1 {
		return "1 " + thing
	}
	return fmt.Sprintf("%d %ss", n, thing)
}

// shownName is the last part of a path, with a "/" when it is a folder.
func shownName(path string) string {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return filepath.Base(path)
	}
	return send.DirName(path) + "/"
}

type receiveOptions struct {
	port        *uint16
	inbox       *string
	maxSize     *int64
	noNotify    *bool
	noClipboard *bool
	noUpdate    *bool
}

func maxSizeFlag(fs *flag.FlagSet) *int64 {
	size := new(int64)
	fs.Func("max-size", "largest accepted file in `bytes`, 0 for no limit (default 0)", func(s string) error {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			return errors.New("want a number of bytes, 0 or more")
		}
		*size = n
		return nil
	})
	return size
}

// absPath makes a path absolute without cleaning it: "link/../x" can be
// another directory than "x".
func absPath(path string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return wd + string(filepath.Separator) + path, nil
}

func receiveFlags(fs *flag.FlagSet) (receiveOptions, error) {
	dir, err := inbox.DefaultDir()
	if err != nil {
		return receiveOptions{}, err
	}
	return receiveOptions{
		port:        portFlag(fs),
		inbox:       fs.String("inbox", dir, "`directory` for received files"),
		maxSize:     maxSizeFlag(fs),
		noNotify:    fs.Bool("no-notify", false, "do not show desktop notifications"),
		noClipboard: fs.Bool("no-clipboard", false, "do not let your other devices replace the clipboard"),
		noUpdate:    fs.Bool("no-update-check", false, "do not look for a new birdcp release once a day"),
	}, nil
}

func runReceive(ctx context.Context, args []string, stderr io.Writer) error {
	fs := newFlags("receive [options]", stderr)
	opts, err := receiveFlags(fs)
	if err != nil {
		return err
	}
	if err := parse(fs, args, 0, 0); err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	if u := ui.New(stderr); u.Live {
		log = slog.New(prettyHandler{u})
	}
	in, err := inbox.Open(*opts.inbox)
	if err != nil {
		return err
	}
	defer in.Close()
	srv := &receive.Server{Inbox: in, Dir: shortDir(*opts.inbox), Log: log, MaxSize: *opts.maxSize, Authorize: authorize}
	if !*opts.noClipboard {
		srv.Clipboard = clipboard.Write
	}
	received, err := history.Default()
	if err != nil {
		return err
	}
	srv.Received = func(a receive.Arrival) {
		// What arrived is safe, so a problem here is only for the log.
		if err := received.Add(entry(a, *opts.inbox)); err != nil {
			log.Warn("could not write the history", "error", err)
		}
		if !*opts.noNotify {
			go notify.Send(context.WithoutCancel(ctx), arrivalNote(a, *opts.inbox))
		}
	}
	if srv.Sync, err = syncing.DefaultStore(); err != nil {
		return err
	}
	if !*opts.noNotify {
		srv.Asked = func(r syncing.Request) {
			go notify.Send(context.WithoutCancel(ctx), notify.Note{Title: r.From.Device + " wants to sync " + r.Name, Message: "Run: birdcp sync accept"})
		}
	}
	if path, err := update.DefaultPath(); err == nil {
		if *opts.noUpdate {
			_ = os.Remove(path) // so no command mentions it
		} else {
			go update.Watch(ctx, path, buildVersion())
		}
	}
	return serve(ctx, srv, *opts.port, *opts.inbox, log)
}

func arrivalNote(a receive.Arrival, dir string) notify.Note {
	if a.Clipboard != "" {
		return clipboardNote(a, dir)
	}
	n := notify.Note{Title: "File from " + a.From.Name, Message: a.Name, Path: arrivalPath(a, dir)}
	if a.Folder {
		n.Title, n.Message = "Folder from "+a.From.Name, a.Name+", "+count(a.Files, "file")
	}
	return n
}

func arrivalPath(a receive.Arrival, dir string) string {
	if abs, err := absPath(dir); err == nil {
		dir = abs
	}
	// Join would clean the path, and "link/../x" can be another directory.
	return strings.TrimRight(dir, "/") + "/" + a.Name
}

// shortDir writes the home directory as "~".
func shortDir(dir string) string {
	if abs, err := absPath(dir); err == nil {
		dir = abs
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return dir
	}
	if rest, ok := strings.CutPrefix(dir, home); ok && (rest == "" || rest[0] == filepath.Separator) {
		return "~" + rest
	}
	return dir
}

const retryEvery = 10 * time.Second

// serve listens on the NetBird address only. It follows the address when
// NetBird starts late, reconnects or moves to another network.
func serve(ctx context.Context, srv *receive.Server, port uint16, dir string, log *slog.Logger) error {
	var lastErr string
	for {
		addr, err := localAddr(ctx)
		if err == nil {
			var l net.Listener
			l, err = (&net.ListenConfig{Control: bind.To(addr)}).Listen(ctx, "tcp", netip.AddrPortFrom(addr, port).String())
			if err == nil {
				lastErr = ""
				log.Info("ready to receive", "address", l.Addr().String(), "inbox", dir)
				err = serveWhile(ctx, srv, l, addr)
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, syscall.EADDRINUSE) {
			return fmt.Errorf("port %d is in use: is birdcp already running?", port)
		}
		if err != nil && err.Error() != lastErr {
			lastErr = err.Error()
			log.Warn("not receiving, will keep trying", "reason", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(retryEvery):
		}
	}
}

// serveWhile serves until NetBird has another address or another interface.
func serveWhile(ctx context.Context, srv *receive.Server, l net.Listener, addr netip.Addr) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	started, _ := bind.Index(addr)
	go func() {
		for range time.Tick(retryEvery) {
			if ctx.Err() != nil {
				return
			}
			// An error can be temporary: only a different address counts.
			if now, err := localAddr(ctx); err == nil && now != addr {
				cancel()
				return
			}
			// NetBird makes its interface again when it restarts.
			if now, err := bind.Index(addr); err == nil && now != started {
				cancel()
				return
			}
		}
	}()
	engine := &syncing.Engine{Store: srv.Sync, Log: srv.Log, Port: syncing.DefaultPort, Devices: func() ([]devices.Device, error) {
		snap, err := loadSnapshot()
		if err != nil {
			return nil, err
		}
		return snap.Devices, nil
	}}
	var wg sync.WaitGroup
	wg.Go(func() { engine.Run(ctx, addr) })
	err := srv.Serve(ctx, l)
	cancel()
	wg.Wait() // Syncthing ends before this process does
	return err
}

func localAddr(ctx context.Context) (netip.Addr, error) {
	st, err := readStatus(ctx)
	if err != nil {
		return netip.Addr{}, err
	}
	return st.LocalAddr()
}

// authorize accepts an address only when it belongs to one of the user's
// devices, both in the saved list and in the live NetBird status.
func authorize(ctx context.Context, addr netip.Addr) (devices.Device, error) {
	// Read on each transfer, so a new `birdcp login` applies at once.
	snap, err := loadSnapshot()
	if err != nil {
		return devices.Device{}, err
	}
	d, ok := snap.ByIP(addr)
	if !ok {
		return devices.Device{}, errors.New("not in your device list: if it is yours, run `birdcp login` on this device")
	}
	st, err := recentStatus(ctx)
	if err != nil {
		return devices.Device{}, err
	}
	return d, snap.Verify(st, d)
}

const statusMaxAge = 2 * time.Second

var statusCache struct {
	sync.Mutex
	status *netbird.Status
	at     time.Time
}

// recentStatus avoids one netbird command for each file of a folder.
func recentStatus(ctx context.Context) (*netbird.Status, error) {
	statusCache.Lock()
	defer statusCache.Unlock()
	if statusCache.status != nil && time.Since(statusCache.at) < statusMaxAge {
		return statusCache.status, nil
	}
	st, err := readStatus(ctx)
	if err != nil {
		return nil, err
	}
	statusCache.status, statusCache.at = st, time.Now()
	return st, nil
}

func loadSnapshot() (*devices.Snapshot, error) {
	path, err := devices.DefaultPath()
	if err != nil {
		return nil, err
	}
	return devices.Load(path)
}

func state(ctx context.Context) (*devices.Snapshot, *netbird.Status, error) {
	snap, err := loadSnapshot()
	if err != nil {
		return nil, nil, err
	}
	st, err := readStatus(ctx)
	return snap, st, err
}

func readStatus(ctx context.Context) (*netbird.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return netbird.Read(ctx)
}

func runService(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	const synopsis = "service install [options] | uninstall"
	if len(args) == 0 {
		newFlags(synopsis, stderr).Usage()
		return errUsage
	}
	switch args[0] {
	case "install":
		fs := newFlags("service install [options]", stderr)
		opts, err := receiveFlags(fs)
		if err != nil {
			return err
		}
		noMenu := menuFlag(fs)
		if err := parse(fs, args[1:], 0, 0); err != nil {
			return err
		}
		dir, err := absPath(*opts.inbox)
		if err != nil {
			return err
		}
		// The service gets the PATH of this command.
		if err := netbird.Installed(); err != nil {
			return err
		}
		path, err := service.Install(ctx, []string{
			"receive",
			"-port=" + strconv.Itoa(int(*opts.port)),
			"-inbox=" + dir,
			"-max-size=" + strconv.FormatInt(*opts.maxSize, 10),
			"-no-notify=" + strconv.FormatBool(*opts.noNotify),
			"-no-clipboard=" + strconv.FormatBool(*opts.noClipboard),
			"-no-update-check=" + strconv.FormatBool(*opts.noUpdate),
		})
		if err != nil {
			return err
		}
		u := ui.New(stdout)
		u.OK("Receiving in the background")
		u.Line(u.Dim("  Files     "), dir)
		u.Line(u.Dim("  Service   "), path)
		// Without the app, notifications still work, with another name.
		if *opts.noNotify {
			err = notify.UninstallApp()
		} else {
			err = notify.InstallApp(ctx)
		}
		if err != nil {
			problem, hint, ok := splitHint(err)
			u.Warn(problem)
			if ok {
				u.Hint(hint)
			}
		}
		setUpMenu(ctx, u, *noMenu)
		if devicesPath, err := devices.DefaultPath(); err == nil {
			if _, err := devices.Load(devicesPath); err != nil {
				u.Warn("Files are refused until you sign in")
				u.Hint("run `birdcp login`")
			}
		}
		return nil
	case "uninstall":
		if err := parse(newFlags("service uninstall", stderr), args[1:], 0, 0); err != nil {
			return err
		}
		u := ui.New(stdout)
		setUpMenu(ctx, u, true)
		// Before the service: when this fails, uninstall can run again.
		if err := notify.UninstallApp(); err != nil {
			return err
		}
		if err := service.Uninstall(ctx); err != nil {
			return err
		}
		u.OK("Service removed. The files you received are still there.")
		return nil
	}
	newFlags(synopsis, stderr).Usage()
	return errUsage
}
