// Package clipboard reads and replaces the clipboard of the desktop session,
// with the tools of the system.
package clipboard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"
)

// The types of content that travel.
const (
	Text = "text/plain"
	PNG  = "image/png"
)

// MaxSize is the largest content that is sent or accepted.
const MaxSize = 32 << 20

// Content is what is on a clipboard.
type Content struct {
	Type string
	Data []byte
}

// Kind is the content in one word, "text" or "image".
func (c Content) Kind() string {
	if c.Type == PNG {
		return "image"
	}
	return "text"
}

// What can be wrong with the content of a clipboard.
var (
	ErrEmpty  = errors.New("the clipboard is empty: copy something first")
	ErrSecret = errors.New("a password manager marked the clipboard as secret, so it was not sent")
	ErrFile   = errors.New("the clipboard has a file, not its content: run `birdcp <file> <device>:`")
	ErrLarge  = fmt.Errorf("the clipboard has more than %d MB: save it to a file and send the file", MaxSize>>20)
	ErrOther  = errors.New("the clipboard has no text and no PNG image: save it to a file and send the file")
)

// UnavailableError means that this device has no clipboard to use.
type UnavailableError struct {
	Reason string
	// Install is the command that solves it. It may be empty.
	Install string
}

func (e *UnavailableError) Error() string {
	if e.Install == "" {
		return e.Reason
	}
	return e.Reason + ": run `" + e.Install + "`"
}

// ErrNoSession means that nobody uses the desktop of this device now.
var ErrNoSession error = &UnavailableError{Reason: "there is no desktop session"}

// Check refuses content that is not what its type says.
func (c Content) Check() error {
	switch {
	case len(c.Data) == 0:
		return ErrEmpty
	case len(c.Data) > MaxSize:
		return ErrLarge
	case c.Type == Text && utf8.Valid(c.Data):
		return nil
	case c.Type == PNG && bytes.HasPrefix(c.Data, []byte("\x89PNG\r\n\x1a\n")):
		return nil
	}
	return ErrOther
}

// Read returns the text or the image on the clipboard.
func Read(ctx context.Context) (Content, error) { return read(ctx, runtime.GOOS) }

func read(ctx context.Context, goos string) (Content, error) {
	var c Content
	var err error
	if goos == "darwin" {
		c, err = readMac(ctx)
	} else {
		err = onDisplay(ctx, false, func(d display) error {
			c, err = d.read(ctx)
			return err
		})
	}
	if err != nil {
		return Content{}, err
	}
	return c, c.Check()
}

// Write replaces the clipboard.
func Write(ctx context.Context, c Content) error { return write(ctx, runtime.GOOS, c) }

func write(ctx context.Context, goos string, c Content) error {
	if goos == "darwin" {
		return writeMac(ctx, c)
	}
	return onDisplay(ctx, true, func(d display) error { return d.write(ctx, c) })
}

// call is one run of a tool. Content goes through stdin, never the arguments,
// which other users can see.
type call struct {
	env   []string
	stdin []byte
	// output is false for a tool that can stay in the background.
	output bool
}

const toolTimeout = 5 * time.Second

func (c call) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	// A file and not a pipe: a tool that stays in the background keeps it open,
	// and the end of a pipe would never come.
	problems, err := os.CreateTemp("", "birdcp-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(problems.Name())
	defer problems.Close()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env, cmd.Stderr, cmd.WaitDelay = c.env, problems, time.Second
	if c.stdin != nil {
		cmd.Stdin = bytes.NewReader(c.stdin)
	}
	var out limited
	if c.output {
		cmd.Stdout = &out
	}
	err = cmd.Run()
	switch {
	case out.full:
		return nil, ErrLarge
	case ctx.Err() != nil:
		return nil, fmt.Errorf("%s did not answer: %w", name, ctx.Err())
	case err != nil:
		text := make([]byte, 1<<10)
		n, _ := problems.ReadAt(text, 0)
		return nil, fmt.Errorf("%s: %w: %s", name, err, bytes.TrimSpace(text[:n]))
	}
	return out.buf.Bytes(), nil
}

// limited stops a tool that prints more than can be sent.
type limited struct {
	buf  bytes.Buffer // not embedded: its ReadFrom would skip the limit
	full bool
}

func (l *limited) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > MaxSize {
		l.full = true
		return 0, ErrLarge
	}
	return l.buf.Write(p)
}

// says reports that a tool failed with one of these messages.
func says(err error, messages ...string) bool {
	for _, m := range messages {
		if err != nil && strings.Contains(err.Error(), m) {
			return true
		}
	}
	return false
}
