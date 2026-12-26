package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/paolomainardi/birdcp/internal/clipboard"
	"github.com/paolomainardi/birdcp/internal/history"
	"github.com/paolomainardi/birdcp/internal/notify"
	"github.com/paolomainardi/birdcp/internal/receive"
	"github.com/paolomainardi/birdcp/internal/ui"
)

func runClip(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlags("clip [options] <device>:", stderr)
	port := portFlag(fs)
	args, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		fs.Usage()
		return errUsage
	}
	device, ok := strings.CutSuffix(args[len(args)-1], ":")
	out, errOut := ui.New(stdout), ui.New(stderr)
	switch {
	case len(args) > 1:
		printError(errOut, errors.New("`birdcp clip` sends the clipboard to one device: run `birdcp clip <device>:`, or `birdcp <file> <device>:` to send a file"))
		return errUsage
	case !ok:
		printError(errOut, fmt.Errorf("the device needs a \":\" at the end: run `birdcp clip %s:`", device))
		return errUsage
	case device == "":
		printError(errOut, errors.New("the device name is missing before \":\": run `birdcp devices` to list them"))
		return errUsage
	}
	snap, st, err := state(ctx)
	if err != nil {
		return err
	}
	d, err := findDevice(snap, device)
	if err != nil {
		return err
	}
	client, err := newClient(snap, st, d, *port)
	if err != nil {
		return err
	}
	content, err := clipboard.Read(ctx)
	if errors.Is(err, clipboard.ErrNoSession) {
		return errors.New("this device has no desktop session, so it has no clipboard: run `birdcp <file> <device>:` to send a file")
	}
	if err != nil {
		return err
	}
	stop := func() {}
	if errOut.Live {
		stop = errOut.Spin("Sending")
	}
	reply, err := client.Clipboard(ctx, content)
	stop()
	if err != nil {
		return err
	}
	defer announceUpdate(ctx, stdout, stderr)
	what := map[string]string{"text": "Text", "image": "Image"}[content.Kind()]
	size := out.Dim("    " + ui.Size(int64(len(content.Data))))
	if reply.Copied {
		out.OK(what + " is on the clipboard of " + out.Bold(d.Name) + size)
		return nil
	}
	out.Warn(what + " saved as a file on " + out.Bold(d.Name) + ": " + ui.Clean(reply.Reason) + size)
	out.Line(out.Dim("In "), ui.Clean(reply.Dir+"/"+reply.Name))
	if clipboard.IsInstall(reply.Install) {
		out.Hint("on " + d.Name + ", run `" + reply.Install + "`")
	}
	return nil
}

// clipboardNote never shows the content: other people can see the screen.
func clipboardNote(a receive.Arrival, dir string) notify.Note {
	n := notify.Note{Title: "Clipboard from " + a.From.Name, Message: "The " + a.Clipboard + " is ready to paste"}
	if a.Name != "" {
		n.Message, n.Path = "Saved as "+a.Name, arrivalPath(a, dir)
	}
	return n
}

// clipboardEntry has no path when the content went on the clipboard.
func clipboardEntry(e history.Entry, a receive.Arrival) history.Entry {
	e.Kind = history.Clipboard
	if a.Name == "" {
		e.Name, e.Path = a.Clipboard, ""
	}
	return e
}
