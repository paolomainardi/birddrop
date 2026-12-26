// Package receive accepts files from the user's own devices.
package receive

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/paolomainardi/birdcp/internal/clipboard"
	"github.com/paolomainardi/birdcp/internal/devices"
	"github.com/paolomainardi/birdcp/internal/inbox"
	"github.com/paolomainardi/birdcp/internal/syncing"
)

// DefaultPort is the TCP port the receiver listens on.
const DefaultPort = 44144

const (
	// maxTransfers has room for two folders of small files. Other senders wait.
	maxTransfers = 64
	idleTimeout  = time.Minute
)

// OffsetHeader says how much of an interrupted file is not sent again.
const OffsetHeader = "Birdcp-Offset"

// Reply is the answer to a stored file.
type Reply struct {
	Name string `json:"name"`
	// Dir is the inbox, as shown to the sender.
	Dir string `json:"dir,omitempty"`
	// Offset is how much of an interrupted file is already there.
	Offset int64 `json:"offset,omitzero"`
}

// Server is the receiving side of birdcp.
type Server struct {
	Inbox *inbox.Inbox
	// Dir tells the sender where files land, for example "~/Downloads".
	Dir string
	// Authorize returns the user's device at an address, or an error.
	Authorize func(context.Context, netip.Addr) (devices.Device, error)
	// Received is called for each file, and once for each folder when it is
	// complete. It may be nil.
	Received func(Arrival)
	// Clipboard replaces the clipboard of this device. Without it, a clipboard
	// is refused.
	Clipboard func(context.Context, clipboard.Content) error
	Log       *slog.Logger
	// MaxSize is the largest accepted file in bytes. Zero means no limit.
	MaxSize int64
	// Sync keeps the requests to sync a folder. Without it, they are refused.
	Sync *syncing.Store
	// Asked is called for each new request to sync. It may be nil.
	Asked func(syncing.Request)
}

// Handler returns the HTTP handler of the receiver.
func (s *Server) Handler() http.Handler {
	slots := make(chan struct{}, maxTransfers)
	arriving := newFolders(s.Received)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/dirs/{path...}", func(w http.ResponseWriter, r *http.Request) {
		if from, ok := s.authorize(w, r); ok {
			s.mkdir(w, r, from, arriving)
		}
	})
	mux.HandleFunc("POST /v1/complete/{name}", func(w http.ResponseWriter, r *http.Request) {
		if from, ok := s.authorize(w, r); ok {
			arriving.finish(from, r.PathValue("name"))
			writeReply(w, http.StatusOK, Reply{})
		}
	})
	mux.HandleFunc("GET /v1/partial", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.authorize(w, r); !ok {
			return
		}
		sum, err := ParseDigest(r.Header.Get("Content-Digest"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeReply(w, http.StatusOK, Reply{Offset: s.Inbox.Offset(sum)})
	})
	mux.HandleFunc("PUT /v1/files/{path...}", func(w http.ResponseWriter, r *http.Request) {
		// Authorization comes first: nothing else is said to other devices.
		from, ok := s.authorize(w, r)
		if !ok {
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			http.Error(w, "too many transfers at once, try again", http.StatusServiceUnavailable)
			return
		}
		s.store(w, r, from, arriving)
	})
	var clipboardBusy sync.Mutex
	mux.HandleFunc("POST /v1/clipboard", func(w http.ResponseWriter, r *http.Request) {
		if from, ok := s.authorize(w, r); ok {
			s.putClipboard(w, r, from, &clipboardBusy)
		}
	})
	if s.Sync != nil {
		mux.HandleFunc("POST /v1/sync", func(w http.ResponseWriter, r *http.Request) {
			if from, ok := s.authorize(w, r); ok {
				s.askSync(w, r, from)
			}
		})
		mux.HandleFunc("GET /v1/sync/{id}", func(w http.ResponseWriter, r *http.Request) {
			if from, ok := s.authorize(w, r); ok {
				state, err := s.Sync.StateFor(from.Name, r.PathValue("id"))
				if err != nil {
					s.syncFailed(w, from, err)
					return
				}
				writeJSON(w, http.StatusOK, syncing.Answer{State: state})
			}
		})
		mux.HandleFunc("GET /v1/sync/{id}/versions", func(w http.ResponseWriter, r *http.Request) {
			if from, ok := s.authorize(w, r); ok {
				s.versions(w, r, from)
			}
		})
	}
	return mux
}

const maxSyncRequest = 16 << 10

func (s *Server) askSync(w http.ResponseWriter, r *http.Request, from devices.Device) {
	var ask syncing.Request
	if err := json.UnmarshalRead(http.MaxBytesReader(w, r.Body, maxSyncRequest), &ask); err != nil {
		http.Error(w, syncing.ErrInvalid.Error(), http.StatusBadRequest)
		return
	}
	// The connection says who asks, never the request.
	ask.From.Device = from.Name
	answer, isNew, err := s.Sync.Ask(r.Context(), ask)
	var missing *syncing.MissingError
	switch {
	case errors.As(err, &missing):
		// The sender shows the command for this device.
		http.Error(w, missing.Install, http.StatusFailedDependency)
		return
	case errors.Is(err, syncing.ErrTooMany):
		http.Error(w, err.Error(), http.StatusTooManyRequests)
		return
	case errors.Is(err, syncing.ErrInvalid):
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case err != nil:
		s.syncFailed(w, from, err)
		return
	}
	if isNew {
		s.Log.Info("asked to sync a folder", "from", from.Name, "folder", ask.Name)
		if s.Asked != nil {
			s.Asked(ask)
		}
	}
	writeJSON(w, http.StatusOK, answer)
}

// versions says whether old versions of a file are here, and since when.
func (s *Server) versions(w http.ResponseWriter, r *http.Request, from devices.Device) {
	answer, err := s.Sync.VersionsFor(r.Context(), from.Name, r.PathValue("id"), r.URL.Query().Get("path"))
	switch {
	case errors.Is(err, syncing.ErrInvalid):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, syncing.ErrNotShared):
		// Not 404: that is what an older birdcp answers.
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		s.Log.Warn("could not look for old versions", "from", from.Name, "error", err)
		http.Error(w, "the sync does not run there right now", http.StatusServiceUnavailable)
	default:
		writeJSON(w, http.StatusOK, answer)
	}
}

func (s *Server) syncFailed(w http.ResponseWriter, from devices.Device, err error) {
	s.Log.Error("could not answer about a sync", "from", from.Name, "error", err)
	http.Error(w, "the other device could not prepare the sync, its log says why", http.StatusInternalServerError)
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) (devices.Device, bool) {
	// WireGuard ties a source address to a peer's key, so the address of the
	// connection identifies the device. Request headers are never trusted.
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err == nil {
		var d devices.Device
		if d, err = s.Authorize(r.Context(), ap.Addr().Unmap()); err == nil {
			return d, true
		}
	}
	s.Log.Warn("refused a sender", "address", r.RemoteAddr, "reason", err)
	http.Error(w, "this device does not accept files from you", http.StatusForbidden)
	return devices.Device{}, false
}

// mkdir creates a directory. A top-level one always gets a new name, so a
// folder is never mixed with one that is already in the inbox.
func (s *Server) mkdir(w http.ResponseWriter, r *http.Request, from devices.Device, arriving *folders) {
	saved, err := s.Inbox.Mkdir(r.PathValue("path"))
	switch {
	case errors.Is(err, inbox.ErrBadName):
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case err != nil:
		s.Log.Error("could not create a folder", "from", from.Name, "error", err)
		http.Error(w, "the receiver could not create the folder", http.StatusInternalServerError)
		return
	}
	name, _ := top(saved)
	arriving.start(from, name)(0, 0, true)
	s.reply(w, saved)
}

func (s *Server) reply(w http.ResponseWriter, saved string) {
	writeReply(w, http.StatusCreated, Reply{Name: saved, Dir: s.Dir})
}

func writeReply(w http.ResponseWriter, status int, reply Reply) { writeJSON(w, status, reply) }

func writeJSON(w http.ResponseWriter, status int, reply any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.MarshalWrite(w, reply)
}

func (s *Server) store(w http.ResponseWriter, r *http.Request, from devices.Device, arriving *folders) {
	name := r.PathValue("path")
	folder, inFolder := top(name)
	var stored int
	var bytes int64
	if inFolder {
		end := arriving.start(from, folder)
		defer func() { end(stored, bytes, stored > 0) }()
	}
	if r.ContentLength < 0 {
		http.Error(w, "the file size is missing", http.StatusLengthRequired)
		return
	}
	var offset int64
	if v := r.Header.Get(OffsetHeader); v != "" {
		var err error
		if offset, err = strconv.ParseInt(v, 10, 64); err != nil || offset < 0 || offset > math.MaxInt64-r.ContentLength {
			http.Error(w, "the offset is invalid", http.StatusBadRequest)
			return
		}
	}
	size := offset + r.ContentLength
	if s.MaxSize > 0 && size > s.MaxSize {
		http.Error(w, "the file is larger than this device accepts", http.StatusRequestEntityTooLarge)
		return
	}
	sum, err := ParseDigest(r.Header.Get("Content-Digest"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	body := &idleReader{r: r, rc: http.NewResponseController(w)}
	saved, err := s.Inbox.Save(inbox.File{Name: name, Size: size, Sum: sum, Offset: offset}, body)
	switch {
	case errors.Is(err, inbox.ErrBadName), errors.Is(err, inbox.ErrChecksum), errors.Is(err, inbox.ErrSize):
		s.Log.Warn("refused a file", "from", from.Name, "reason", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case errors.Is(err, inbox.ErrOffset):
		http.Error(w, err.Error(), http.StatusConflict)
		return
	case err != nil:
		s.Log.Error("could not store a file", "from", from.Name, "file", name, "error", err)
		http.Error(w, "the receiver could not store the file", http.StatusInternalServerError)
		return
	}
	s.Log.Info("received a file", "from", from.Name, "file", saved, "bytes", size)
	stored, bytes = 1, size
	// The files of a folder are announced together, when it is complete.
	if s.Received != nil && !inFolder {
		s.Received(Arrival{From: from, Name: saved, Size: size})
	}
	s.reply(w, saved)
}

// Serve handles requests on l until ctx is done.
func (s *Server) Serve(ctx context.Context, l net.Listener) error {
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// For requests that are refused; idleReader extends it for the others.
		ReadTimeout:    idleTimeout,
		IdleTimeout:    idleTimeout,
		MaxHeaderBytes: 16 << 10,
		ErrorLog:       slog.NewLogLogger(s.Log.Handler(), slog.LevelDebug),
	}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	err := srv.Serve(l)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// idleReader ends a transfer that sends nothing for idleTimeout, without
// limiting how long a large file may take.
type idleReader struct {
	r  *http.Request
	rc *http.ResponseController
}

func (i *idleReader) Read(p []byte) (int, error) {
	// Some test writers do not support deadlines; real connections do.
	_ = i.rc.SetReadDeadline(time.Now().Add(idleTimeout))
	return i.r.Body.Read(p)
}

// FormatDigest writes a SHA-256 sum as a Content-Digest value (RFC 9530).
func FormatDigest(sum []byte) string {
	return "sha-256=:" + base64.StdEncoding.EncodeToString(sum) + ":"
}

// ParseDigest reads a value written by FormatDigest.
func ParseDigest(value string) ([]byte, error) {
	errDigest := errors.New("the file checksum is missing or invalid")
	enc, ok := strings.CutPrefix(value, "sha-256=:")
	if !ok {
		return nil, errDigest
	}
	enc, ok = strings.CutSuffix(enc, ":")
	if !ok {
		return nil, errDigest
	}
	sum, err := base64.StdEncoding.DecodeString(enc)
	if err != nil || len(sum) != sha256.Size {
		return nil, errDigest
	}
	return sum, nil
}
