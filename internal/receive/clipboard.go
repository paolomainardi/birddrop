package receive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"

	"github.com/paolomainardi/birdcp/internal/clipboard"
	"github.com/paolomainardi/birdcp/internal/devices"
	"github.com/paolomainardi/birdcp/internal/inbox"
)

// ClipboardReply says where the content of a clipboard went.
type ClipboardReply struct {
	// Copied means that it is on the clipboard. Otherwise it is a file.
	Copied bool   `json:"copied"`
	Name   string `json:"name,omitempty"`
	Dir    string `json:"dir,omitempty"`
	// Reason says why it is a file, and Install is the command that solves it.
	Reason  string `json:"reason,omitempty"`
	Install string `json:"install,omitempty"`
}

// clipboardNames are the files for content that cannot go on the clipboard.
var clipboardNames = map[string]string{clipboard.Text: "clipboard.txt", clipboard.PNG: "clipboard.png"}

// putClipboard replaces the clipboard of this device. busy allows one at a
// time, because the content is in memory.
func (s *Server) putClipboard(w http.ResponseWriter, r *http.Request, from devices.Device, busy *sync.Mutex) {
	if s.Clipboard == nil {
		http.Error(w, "this device does not accept a clipboard", http.StatusLocked)
		return
	}
	kind, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	charset := params["charset"]
	if err != nil || clipboardNames[kind] == "" || charset != "" && !strings.EqualFold(charset, "utf-8") {
		http.Error(w, "this device accepts only text and PNG images", http.StatusUnsupportedMediaType)
		return
	}
	if r.ContentLength < 0 {
		http.Error(w, "the size is missing", http.StatusLengthRequired)
		return
	}
	if r.ContentLength > clipboard.MaxSize || s.MaxSize > 0 && r.ContentLength > s.MaxSize {
		http.Error(w, "the clipboard is larger than this device accepts", http.StatusRequestEntityTooLarge)
		return
	}
	sum, err := ParseDigest(r.Header.Get("Content-Digest"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !busy.TryLock() {
		http.Error(w, "another clipboard is arriving, try again", http.StatusServiceUnavailable)
		return
	}
	defer busy.Unlock()
	data, err := io.ReadAll(&idleReader{r: r, rc: http.NewResponseController(w)})
	if err != nil {
		http.Error(w, "the clipboard did not arrive", http.StatusBadRequest)
		return
	}
	c := clipboard.Content{Type: kind, Data: data}
	if got := sha256.Sum256(data); !bytes.Equal(got[:], sum) || c.Check() != nil {
		s.Log.Warn("refused a clipboard", "from", from.Name)
		http.Error(w, "the content of the clipboard is not valid", http.StatusBadRequest)
		return
	}
	// The content is here: a sender that leaves now does not stop it.
	reply, err := s.keepClipboard(context.WithoutCancel(r.Context()), c, sum)
	if err != nil {
		s.Log.Error("could not store a clipboard", "from", from.Name, "error", err)
		http.Error(w, "the receiver could not store the clipboard", http.StatusInternalServerError)
		return
	}
	// Never the content: the log is a file.
	s.Log.Info("received a clipboard", "from", from.Name, "type", kind, "bytes", len(data), "file", reply.Name)
	if s.Received != nil {
		s.Received(Arrival{From: from, Name: reply.Name, Clipboard: c.Kind(), Size: int64(len(data))})
	}
	writeJSON(w, http.StatusOK, reply)
}

// keepClipboard puts the content on the clipboard, or in the inbox when this
// device has none.
func (s *Server) keepClipboard(ctx context.Context, c clipboard.Content, sum []byte) (ClipboardReply, error) {
	problem := s.Clipboard(ctx, c)
	if problem == nil {
		return ClipboardReply{Copied: true}, nil
	}
	reply := ClipboardReply{Dir: s.Dir, Reason: "its clipboard did not work, and its log says why"}
	if u, ok := errors.AsType[*clipboard.UnavailableError](problem); ok {
		reply.Reason, reply.Install = u.Reason, u.Install
	}
	s.Log.Warn("could not use the clipboard", "reason", problem)
	var err error
	reply.Name, err = s.Inbox.Save(inbox.File{Name: clipboardNames[c.Type], Size: int64(len(c.Data)), Sum: sum}, bytes.NewReader(c.Data))
	return reply, err
}
