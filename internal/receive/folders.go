package receive

import (
	"strings"
	"sync"
	"time"

	"github.com/paolomainardi/birdcp/internal/devices"
)

// Arrival is a file, a folder with everything in it, or a clipboard.
type Arrival struct {
	From devices.Device
	Name string
	// Files is the number of files of a folder that arrived.
	Files  int
	Folder bool
	Size   int64
	// Clipboard is "text" or "image" for a clipboard. Name is then empty,
	// unless it was saved as a file.
	Clipboard string
}

// quietAfter ends a folder when its sender does not say that it is complete:
// it was interrupted, or it has an older birdcp. It is long because a sender is
// quiet while it reads a large file, before it sends it.
const quietAfter = 10 * time.Minute

// folders follows the folders that are arriving, to announce each one once.
type folders struct {
	announce func(Arrival)

	mu   sync.Mutex
	open map[string]*openFolder
}

type openFolder struct {
	Arrival
	active int
	// exists is false while everything was refused.
	exists bool
	// complete means that the sender has nothing more to send.
	complete bool
	last     time.Time
	timer    *time.Timer
}

func newFolders(announce func(Arrival)) *folders {
	return &folders{announce: announce, open: map[string]*openFolder{}}
}

// top is the folder of the inbox that holds a path, if it is in one.
func top(path string) (string, bool) {
	name, _, inside := strings.Cut(path, "/")
	return name, inside
}

// start notes that something of a folder is arriving. The returned function
// ends it, with the files and the bytes that it stored and whether it worked.
func (f *folders) start(from devices.Device, name string) (end func(files int, size int64, ok bool)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o := f.open[name]
	if o == nil {
		o = &openFolder{From: from, Name: name, Folder: true}
		o.timer = time.AfterFunc(quietAfter, func() { f.quiet(name, o) })
		f.open[name] = o
	}
	o.active++
	return func(files int, size int64, ok bool) {
		f.mu.Lock()
		o.active--
		o.Files += files
		o.Size += size
		o.exists = o.exists || ok
		o.last = time.Now()
		o.timer.Reset(quietAfter)
		done := o.active == 0 && (o.complete || !o.exists)
		f.closeAndUnlock(name, o, done)
	}
}

// finish notes that the sender has nothing more for a folder.
func (f *folders) finish(from devices.Device, name string) {
	f.mu.Lock()
	o := f.open[name]
	if o == nil || o.From.Name != from.Name {
		f.mu.Unlock()
		return
	}
	o.complete = true
	f.closeAndUnlock(name, o, o.active == 0)
}

func (f *folders) quiet(name string, o *openFolder) {
	f.mu.Lock()
	// Something can have arrived between the timer and this.
	f.closeAndUnlock(name, o, f.open[name] == o && o.active == 0 && time.Since(o.last) >= quietAfter)
}

// closeAndUnlock forgets a folder that is done, and announces it if it exists.
func (f *folders) closeAndUnlock(name string, o *openFolder, done bool) {
	if done {
		o.timer.Stop()
		delete(f.open, name)
	}
	arrival, announce := o.Arrival, done && o.exists && f.announce != nil
	f.mu.Unlock()
	if announce {
		f.announce(arrival)
	}
}
