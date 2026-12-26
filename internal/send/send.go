// Package send delivers files to one of the user's own devices.
package send

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/paolomainardi/birdcp/internal/bind"
	"github.com/paolomainardi/birdcp/internal/inbox"
	"github.com/paolomainardi/birdcp/internal/netbird"
	"github.com/paolomainardi/birdcp/internal/receive"
	"github.com/paolomainardi/birdcp/internal/syncing"
)

// ErrIsDir means File was given a directory.
var ErrIsDir = errors.New("is a directory: add -r to send it")

// The other device cannot be reached at all, whatever the file is.
var (
	errNotRunning = errors.New("birdcp is not running on the other device: run `birdcp service install` there")
	errNoAnswer   = errors.New("the other device does not answer: check that it is on, and that a NetBird access policy allows the birdcp port")
)

// Unreachable reports that another file would fail in the same way.
func Unreachable(err error) bool {
	return errors.Is(err, errNotRunning) || errors.Is(err, errNoAnswer)
}

// ErrLost means the connection broke during a copy.
var ErrLost = errors.New("the connection was lost: copy this file again to continue it")

// Client sends files to one receiver.
type Client struct {
	base string
	http *http.Client
	// large has room for the files over inbox.ResumeSize that travel at once.
	large chan struct{}
}

// parallel is how many files of a folder travel at once. Small files spend
// most of their time waiting for an answer. Large ones fill the connection, so
// only a few of them travel together.
const (
	parallel      = 32
	parallelLarge = 8
)

// Route says how a client may reach the receiver.
type Route struct {
	// To is the address of the receiver.
	To netip.AddrPort
	// From is the NetBird address of this device. Connections start from it and
	// use only its interface, so they cannot leave through another network.
	From netip.Addr
	// Verify runs before each new connection. An error stops the copy.
	Verify func(context.Context) error
}

// New returns a client for one receiver.
func New(route Route) *Client {
	return &Client{
		base:  "http://" + route.To.String(),
		large: make(chan struct{}, parallelLarge),
		http: &http.Client{
			// No proxy and no redirect: files go to this address only.
			Transport: &http.Transport{
				DialContext:           route.dial,
				ResponseHeaderTimeout: 2 * time.Minute,
				MaxIdleConnsPerHost:   parallel,
				ExpectContinueTimeout: 30 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// dial connects with a limit on how long one write can wait, so a receiver
// that stops reading cannot hold the sender forever.
func (r Route) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if err := r.Verify(ctx); err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: 15 * time.Second, LocalAddr: net.TCPAddrFromAddrPort(netip.AddrPortFrom(r.From, 0)), Control: bind.To(r.From)}
	conn, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	return stallConn{conn}, nil
}

type stallConn struct{ net.Conn }

func (c stallConn) Write(p []byte) (int, error) {
	if err := c.SetWriteDeadline(time.Now().Add(time.Minute)); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}

// Progress is told how much of a stage is done. It may be nil.
type Progress func(stage string, done, total int64)

// Sent describes a delivered file.
type Sent struct {
	// Name is the name the receiver stored the file under.
	Name string
	// Dir is the receiver's inbox. Older receivers do not report it.
	Dir  string
	Size int64
	// Resumed is how much was already there from an interrupted copy.
	Resumed int64
}

// File sends one file.
func (c *Client) File(ctx context.Context, path string, progress Progress) (Sent, error) {
	f, err := openRegular(path)
	if err != nil {
		return Sent{}, err
	}
	defer f.Close()
	return c.put(ctx, f, filepath.Base(path), progress)
}

// Content sends an open file from its start, under the given name.
func (c *Client) Content(ctx context.Context, f *os.File, name string, progress Progress) (Sent, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return Sent{}, reason(err)
	}
	return c.put(ctx, f, name, progress)
}

// openFlags do not wait for the writer of a named pipe.
const openFlags = os.O_RDONLY | syscall.O_NONBLOCK

func openRegular(path string) (*os.File, error) {
	f, err := os.OpenFile(path, openFlags, 0)
	if err != nil {
		return nil, reason(err)
	}
	if err := checkRegular(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// checkRegular looks at the open file, which cannot be swapped any more.
func checkRegular(f *os.File) error {
	info, err := f.Stat()
	switch {
	case err != nil:
		return reason(err)
	case info.IsDir():
		return ErrIsDir
	case !info.Mode().IsRegular():
		return errors.New("is not a regular file")
	}
	return nil
}

// put sends an open file under the name target, with "/" separators.
func (c *Client) put(ctx context.Context, f *os.File, target string, progress Progress) (Sent, error) {
	info, err := f.Stat()
	if err != nil {
		return Sent{}, reason(err)
	}
	if info.Size() >= inbox.ResumeSize {
		c.large <- struct{}{}
		defer func() { <-c.large }()
	}
	progress = forward(progress)
	h := sha256.New()
	size, err := io.Copy(h, &meter{r: f, stage: "Reading", total: info.Size(), progress: progress, ctx: ctx})
	if err != nil {
		return Sent{}, err
	}
	digest := receive.FormatDigest(h.Sum(nil))
	var offset int64
	if size >= inbox.ResumeSize {
		if offset, err = c.offset(ctx, digest); err != nil {
			return Sent{}, err
		}
		offset = min(offset, size)
	}
	reply, err := c.uploadWhenFree(ctx, f, target, digest, offset, size, progress)
	if errors.Is(err, errConflict) {
		// Another copy of the same content took the unfinished file.
		offset = 0
		reply, err = c.uploadWhenFree(ctx, f, target, digest, 0, size, progress)
	}
	if err != nil {
		return Sent{}, err
	}
	return Sent{Name: reply.Name, Dir: reply.Dir, Size: size, Resumed: offset}, nil
}

// forward hides that a second attempt starts again from the beginning.
func forward(progress Progress) Progress {
	if progress == nil {
		return func(string, int64, int64) {}
	}
	var mu sync.Mutex
	var current string
	var high int64
	return func(stage string, done, total int64) {
		mu.Lock()
		defer mu.Unlock()
		if stage != current {
			current, high = stage, 0
		}
		high = max(high, done)
		progress(stage, high, total)
	}
}

var (
	errConflict = errors.New("the other device is busy with the same file, try again")
	errBusy     = errors.New("the other device is busy with other copies, try again")
)

// uploadWhenFree waits and tries again, for up to about 25 seconds, while the
// receiver has no room because of other copies.
func (c *Client) uploadWhenFree(ctx context.Context, f *os.File, target, digest string, offset, size int64, progress Progress) (receive.Reply, error) {
	for wait := 100 * time.Millisecond; ; wait *= 2 {
		reply, err := c.upload(ctx, f, target, digest, offset, size, progress)
		if !errors.Is(err, errBusy) || wait > 15*time.Second {
			return reply, err
		}
		select {
		case <-ctx.Done():
			return reply, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// upload sends f from offset to size.
func (c *Client) upload(ctx context.Context, f *os.File, target, digest string, offset, size int64, progress Progress) (receive.Reply, error) {
	// http.NoBody keeps "Content-Length: 0" when there is nothing to send.
	var body io.Reader = http.NoBody
	if size > offset {
		// A section has its own position: an earlier request can still read f.
		body = &meter{r: io.NewSectionReader(f, offset, size-offset), stage: "Sending", done: offset, total: size, progress: progress, ctx: ctx}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.base+"/v1/files/"+escape(target), body)
	if err != nil {
		return receive.Reply{}, err
	}
	req.ContentLength = size - offset
	if offset > 0 {
		req.Header.Set(receive.OffsetHeader, strconv.FormatInt(offset, 10))
	}
	req.Header.Set("Content-Digest", digest)
	if size-offset > 1<<20 {
		// Wait for the receiver's answer before sending the content, so a large
		// file that is refused is never transmitted.
		req.Header.Set("Expect", "100-continue")
	}
	return c.do(req)
}

// offset asks how much of an interrupted copy of the same content is there.
func (c *Client) offset(ctx context.Context, digest string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v1/partial", http.NoBody)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Digest", digest)
	reply, err := c.do(req)
	return max(reply.Offset, 0), err
}

func (c *Client) mkdir(ctx context.Context, target string) (receive.Reply, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/dirs/"+escape(target), http.NoBody)
	if err != nil {
		return receive.Reply{}, err
	}
	return c.do(req)
}

// complete tells the receiver that a folder has everything. Older ones do not
// know it, and nothing depends on it.
func (c *Client) complete(ctx context.Context, name string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/complete/"+url.PathEscape(name), http.NoBody)
	if err == nil {
		_, _ = c.do(req)
	}
}

// escape keeps the "/" between names and escapes everything else.
func escape(target string) string {
	parts := strings.Split(target, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func (c *Client) do(req *http.Request) (receive.Reply, error) {
	var reply receive.Reply
	err := c.exchange(req, &reply)
	return reply, explainCopy(err)
}

// explainCopy adds what only matters while files are copied.
func explainCopy(err error) error {
	err = explain(err)
	if lost(err) {
		return ErrLost
	}
	if answer, ok := errors.AsType[*answerError](err); ok {
		switch answer.code {
		case http.StatusConflict:
			return errConflict
		case http.StatusServiceUnavailable:
			return errBusy
		}
	}
	return err
}

// answerError is an answer that only some requests expect.
type answerError struct {
	code int
	text string
}

func (e *answerError) Error() string { return fmt.Sprintf("the other device answered %q", e.text) }

// exchange sends a request and reads the answer into out.
func (c *Client) exchange(req *http.Request, out any) error {
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	resp, err := c.http.Do(req.WithContext(ctx))
	if err != nil {
		return explain(err)
	}
	defer resp.Body.Close()
	// The answer is short: do not wait for a receiver that stops halfway.
	defer time.AfterFunc(30*time.Second, cancel).Stop()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return err
	}
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated:
	case http.StatusForbidden:
		return errors.New("the other device does not know this one: run `birdcp login` there")
	case http.StatusNotFound:
		return errors.New("the other device has an older birdcp: update it there")
	default:
		return &answerError{resp.StatusCode, strings.TrimSpace(string(data))}
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("unexpected answer from the other device: %w", err)
	}
	return nil
}

// AskSync asks the other device to sync a folder.
func (c *Client) AskSync(ctx context.Context, r syncing.Request) (syncing.Answer, error) {
	var answer syncing.Answer
	data, err := json.Marshal(r)
	if err != nil {
		return answer, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/sync", bytes.NewReader(data))
	if err != nil {
		return answer, err
	}
	err = c.exchange(req, &answer)
	if refused, ok := errors.AsType[*answerError](err); ok {
		switch refused.code {
		case http.StatusFailedDependency:
			err = &syncing.MissingError{Install: refused.text}
		case http.StatusTooManyRequests:
			err = syncing.ErrTooMany
		}
	}
	return answer, err
}

// SyncState asks the other device where a folder stands there.
func (c *Client) SyncState(ctx context.Context, id string) (string, error) {
	var answer syncing.Answer
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v1/sync/"+url.PathEscape(id), http.NoBody)
	if err != nil {
		return "", err
	}
	err = c.exchange(req, &answer)
	return answer.State, err
}

// SyncVersions asks when the old versions of a file on the other device were
// replaced. name is the path below the synced folder.
func (c *Client) SyncVersions(ctx context.Context, id, name string) ([]time.Time, error) {
	var answer syncing.KeptAnswer
	where := c.base + "/v1/sync/" + url.PathEscape(id) + "/versions?" + url.Values{"path": {name}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, where, http.NoBody)
	if err != nil {
		return nil, err
	}
	err = c.exchange(req, &answer)
	return answer.Replaced, err
}

// explain turns a failed request into what the user can do about it.
func explain(err error) error {
	// The address in it means nothing to the user.
	if ue, ok := errors.AsType[*url.Error](err); ok {
		err = ue.Err
	}
	oe, isNet := errors.AsType[*net.OpError](err)
	dialing := isNet && oe.Op == "dial"
	switch {
	case errors.Is(err, syscall.ECONNREFUSED):
		return errNotRunning
	case dialing && errors.Is(err, syscall.EADDRNOTAVAIL), errors.Is(err, bind.ErrNoInterface):
		return netbird.ErrNotConnected
	case dialing && oe.Timeout(), errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTDOWN):
		return errNoAnswer
	}
	return err
}

// lost reports that an open connection broke or stalled.
func lost(err error) bool {
	if oe, ok := errors.AsType[*net.OpError](err); ok && (oe.Op == "read" || oe.Op == "write") {
		return true
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// meter reports what is read through it, and stops when ctx is done.
type meter struct {
	r           io.Reader
	stage       string
	done, total int64
	progress    Progress
	ctx         context.Context //nolint:containedctx // lives as long as one transfer
}

func (m *meter) Read(p []byte) (int, error) {
	if err := m.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := m.r.Read(p)
	m.done += int64(n)
	m.progress(m.stage, m.done, m.total)
	return n, err
}
