// Package history remembers what this device received, in a file that stays
// on it.
package history

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/paolomainardi/birdcp/internal/devices"
)

// The kinds of entries.
const (
	File      = "file"
	Folder    = "folder"
	Clipboard = "clipboard"
)

// Entry is one arrival.
type Entry struct {
	Time   time.Time `json:"time"`
	Device string    `json:"device"`
	Name   string    `json:"name"`
	Kind   string    `json:"kind"`
	Files  int       `json:"files"`
	Size   int64     `json:"size"`
	// Path is where it landed. The user can have moved it since then. It is
	// empty for a clipboard that was not saved as a file.
	Path string `json:"path"`
}

// maxSize is how large the file can grow before the older half goes away. It
// has room for thousands of entries.
const maxSize = 1 << 20

// Log is the list on disk, with one JSON object on each line.
type Log struct {
	path string
	max  int64
}

// Default is next to the device list.
func Default() (*Log, error) {
	path, err := devices.DefaultPath()
	if err != nil {
		return nil, err
	}
	return &Log{filepath.Join(filepath.Dir(path), "history.jsonl"), maxSize}, nil
}

// Add appends an entry.
func (l *Log) Add(e Entry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	dir := filepath.Dir(l.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// The lock is on the directory, because shorten replaces the file.
	lock, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	if err := l.shorten(); err != nil {
		return err
	}
	f, err := os.OpenFile(l.path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	// A crash can leave half a line. It must not damage this one too.
	last := []byte{'\n'}
	if info, err := f.Stat(); err == nil && info.Size() > 0 {
		_, _ = f.ReadAt(last, info.Size()-1)
	}
	if last[0] != '\n' {
		line = append([]byte{'\n'}, line...)
	}
	_, err = f.Write(line)
	return errors.Join(err, f.Close())
}

// shorten keeps the newest half of a file that is too large.
func (l *Log) shorten() error {
	info, err := os.Stat(l.path)
	if errors.Is(err, fs.ErrNotExist) || err == nil && info.Size() < l.max {
		return nil
	}
	if err != nil {
		return err
	}
	f, err := os.Open(l.path)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.NewSectionReader(f, info.Size()-l.max/2, l.max/2))
	if err != nil {
		return err
	}
	_, whole, _ := bytes.Cut(data, []byte{'\n'}) // the first line is cut
	return devices.WriteFile(l.path, whole)
}

// Load returns the entries, the newest first. It skips damaged lines.
func (l *Log) Load() ([]Entry, error) {
	data, err := os.ReadFile(l.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	entries := []Entry{}
	for _, line := range slices.Backward(bytes.Split(data, []byte{'\n'})) {
		var e Entry
		if json.Unmarshal(line, &e) == nil && !e.Time.IsZero() {
			entries = append(entries, e)
		}
	}
	return entries, nil
}
