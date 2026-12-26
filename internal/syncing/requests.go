package syncing

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

// Where a folder stands on the other device.
const (
	// Waiting means the user has not answered yet.
	Waiting = "waiting"
	// Accepted means the folder is shared with the device that asks.
	Accepted = "accepted"
	// Unknown means it was declined, stopped or never asked.
	Unknown = "unknown"
)

// Answer is what a device says about a folder of another one.
type Answer struct {
	SyncthingID string `json:"syncthingId,omitempty"`
	State       string `json:"state"`
}

const maxRequests = 20

// ErrTooMany means the user has to answer some requests first.
var ErrTooMany = errors.New("too many requests are waiting")

// Ask keeps a request from another device until the user answers it. Asking
// again for the same folder replaces the request. isNew is false then.
func (s *Store) Ask(ctx context.Context, r Request) (answer Answer, isNew bool, err error) {
	if err := r.check(); err != nil {
		return Answer{}, false, err
	}
	id, err := s.Prepare(ctx)
	if err != nil {
		return Answer{}, false, err
	}
	answer = Answer{SyncthingID: id, State: Waiting}
	err = s.Update(func(st *State) error {
		if f, ok := st.Folder(r.ID); ok && f.Has(r.From.Device) {
			f.SetPeer(r.From) // it can have a new Syncthing
			answer.State = Accepted
			return nil
		}
		r.At = time.Now()
		same := func(o Request) bool {
			return o.From.Device == r.From.Device && (o.ID == r.ID || o.Name == r.Name && o.Dir == r.Dir)
		}
		if i := slices.IndexFunc(st.Requests, same); i >= 0 {
			st.Requests[i] = r
			return nil
		}
		waiting := 0
		for _, o := range st.Requests {
			if o.From.Device == r.From.Device {
				waiting++
			}
		}
		if waiting >= maxRequests {
			return ErrTooMany
		}
		isNew = true
		st.Requests = append(st.Requests, r)
		return nil
	})
	return answer, isNew, err
}

// StateFor says where a folder stands for the device that asks.
func (s *Store) StateFor(device, id string) (string, error) {
	st, err := s.Load()
	if err != nil {
		return "", err
	}
	if f, ok := st.Folder(id); ok && f.Has(device) {
		return Accepted, nil
	}
	if slices.ContainsFunc(st.Requests, func(r Request) bool { return r.is(id, device) }) {
		return Waiting, nil
	}
	return Unknown, nil
}

// ErrHasFiles means that a request would be mixed with files that are here.
var ErrHasFiles = errors.New("the folder already has files")

// Accept starts to sync a request into dir, and creates dir when it is
// missing. Without merge, it refuses a folder that already has files.
func (s *Store) Accept(r Request, dir string, merge bool) (Folder, error) {
	var out Folder
	err := s.Update(func(st *State) error {
		i := slices.IndexFunc(st.Requests, func(o Request) bool { return o.is(r.ID, r.From.Device) })
		if i < 0 {
			return errors.New("this request is not there any more: run `birdcp sync list` to see the others")
		}
		r = st.Requests[i]
		if f, ok := st.Folder(r.ID); ok {
			// One more device for a folder that is here: it gets all its files.
			if _, err := os.Stat(filepath.Join(f.Path, marker)); err != nil {
				return fmt.Errorf("%s is not there now: bring it back first", f.Path)
			}
			if err := checkEmpty(f.Path, merge); err != nil {
				return err
			}
			f.SetPeer(r.From)
			out = *f
		} else {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return err
			}
			path, err := s.checkFolder(*st, dir)
			if err != nil {
				return err
			}
			if err := checkEmpty(path, merge); err != nil {
				return err
			}
			out = Folder{ID: r.ID, Path: path, Peers: []Peer{r.From}}
			st.Folders = append(st.Folders, out)
		}
		st.Requests = slices.Delete(st.Requests, i, i+1)
		return nil
	})
	return out, err
}

func checkEmpty(dir string, merge bool) error {
	if merge {
		return nil
	}
	has, err := HasFiles(dir)
	if err == nil && has {
		err = ErrHasFiles
	}
	return err
}

// Decline forgets a request.
func (s *Store) Decline(r Request) error {
	return s.Update(func(st *State) error {
		st.Requests = slices.DeleteFunc(st.Requests, func(o Request) bool { return o.is(r.ID, r.From.Device) })
		return nil
	})
}

// Share remembers that this device syncs a folder with a peer.
func (s *Store) Share(id, path string, p Peer) error {
	return s.Update(func(st *State) error {
		if f, ok := st.Folder(id); ok {
			f.SetPeer(p)
			return nil
		}
		path, err := s.checkFolder(*st, path)
		if err != nil {
			return err
		}
		st.Folders = append(st.Folders, Folder{ID: id, Path: path, Peers: []Peer{p}})
		return nil
	})
}

// Stop ends the sync of a folder with one device, or with all when device is
// empty. The files stay.
//
// It returns when Syncthing knows, so that a file deleted right after it is
// not deleted on the other device.
func (s *Store) Stop(ctx context.Context, id, device string) error {
	if err := s.forget(id, device); err != nil {
		return err
	}
	st, err := s.Load()
	if err != nil {
		return err
	}
	want := 0 // devices that still have the folder, with this one
	if f, ok := st.Folder(id); ok {
		want = len(f.Peers) + 1
	}
	api := s.api(st.Identity.APIKey)
	defer api.http.CloseIdleConnections()
	for end := time.Now().Add(stopNoticed); ; {
		var folders []folderXML
		if err := api.get(ctx, "/rest/config/folders", nil, &folders); errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, fs.ErrNotExist) {
			return nil // Syncthing does not run
		} else if err != nil {
			folders = []folderXML{{ID: id}} // not known: ask again
		}
		i := slices.IndexFunc(folders, func(f folderXML) bool { return f.ID == id })
		if ctx.Err() == nil && (i < 0 || len(folders[i].Devices) > 0 && len(folders[i].Devices) <= want) {
			return nil
		}
		if time.Now().After(end) || ctx.Err() != nil {
			return errors.New("the folder can still sync for a moment, do not delete files yet: run `birdcp service install` to be sure")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

const stopNoticed = 15 * time.Second

func (s *Store) forget(id, device string) error {
	return s.Update(func(st *State) error {
		f, ok := st.Folder(id)
		if !ok {
			return nil
		}
		f.Peers = slices.DeleteFunc(f.Peers, func(p Peer) bool { return device == "" || p.Device == device })
		if len(f.Peers) == 0 {
			st.Folders = slices.DeleteFunc(st.Folders, func(o Folder) bool { return o.ID == id })
		}
		return nil
	})
}

// Find returns the synced folder at a path, following links.
func (st State) Find(path string) (Folder, bool) {
	resolved, err := realPath(path)
	if err != nil {
		return Folder{}, false
	}
	return st.only(func(f Folder) bool { return same(f.Path, resolved) })
}

// Lookup returns the folder the user means with a path or a name. The folder
// itself can be gone.
func (st State) Lookup(name string) (Folder, error) {
	if f, ok := st.Find(name); ok {
		return f, nil
	}
	if abs, err := filepath.Abs(name); err == nil {
		if f, ok := st.only(func(f Folder) bool { return f.Path == abs }); ok {
			return f, nil
		}
	}
	if f, ok := st.only(func(f Folder) bool { return f.Name() == name }); ok {
		return f, nil
	}
	if slices.ContainsFunc(st.Folders, func(f Folder) bool { return f.Name() == name }) {
		return Folder{}, fmt.Errorf("more than one folder is called %q: run `birdcp sync list` and use the whole path", name)
	}
	return Folder{}, fmt.Errorf("%s is not in sync: run `birdcp sync list` to see the folders", name)
}

// only returns the folder that matches, when there is exactly one.
func (st State) only(match func(Folder) bool) (Folder, bool) {
	var found []Folder
	for _, f := range st.Folders {
		if match(f) {
			found = append(found, f)
		}
	}
	if len(found) != 1 {
		return Folder{}, false
	}
	return found[0], true
}

func realPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// CheckFolder returns the real path of a folder that can be synced.
func (s *Store) CheckFolder(path string) (string, error) {
	st, err := s.Load()
	if err != nil {
		return "", err
	}
	return s.checkFolder(st, path)
}

func (s *Store) checkFolder(st State, path string) (string, error) {
	resolved, err := realPath(path)
	if err != nil {
		if pe, ok := errors.AsType[*fs.PathError](err); ok {
			err = pe.Err
		}
		return "", fmt.Errorf("%s: %w", path, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a folder: run `birdcp %s <device>:` to copy it", path, path)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if home, err := realPath(home); err == nil && within(home, resolved) {
		return "", fmt.Errorf("%s holds your whole home folder: choose a folder inside it", path)
	}
	if own, err := realPath(s.dir); err == nil && (within(own, resolved) || within(resolved, own)) {
		return "", fmt.Errorf("%s holds the settings of birdcp: choose another folder", path)
	}
	for _, f := range st.Folders {
		switch {
		case same(f.Path, resolved):
			return "", fmt.Errorf("%s is already in sync with %s", path, f.Peers[0].Device)
		case within(f.Path, resolved), within(resolved, f.Path):
			return "", fmt.Errorf("%s and %s are inside each other: only one of them can be in sync", path, f.Path)
		}
	}
	return resolved, nil
}

// same reports whether two paths are one folder. Names can differ in upper and
// lower case on macOS.
func same(a, b string) bool {
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return a == b || errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

// within reports whether path is dir or below it. It compares the folders and
// not their names, as same does.
func within(path, dir string) bool {
	want, err := os.Stat(dir)
	if err != nil {
		rel, err := filepath.Rel(dir, path)
		return err == nil && filepath.IsLocal(rel)
	}
	for {
		if info, err := os.Stat(path); err == nil && os.SameFile(info, want) {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

// marker is the folder Syncthing puts in every folder it syncs. Without it, it
// stops, so a disk that is not mounted does not look like deleted files.
const (
	marker   = ".stfolder"
	versions = ".stversions"
)

// HasFiles reports whether a folder holds something of the user. It is false
// for a folder that does not exist.
func HasFiles(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return slices.ContainsFunc(entries, func(e fs.DirEntry) bool {
		return !slices.Contains([]string{marker, versions, ownIgnores, ".DS_Store"}, e.Name())
	}), err
}

// Contents counts the files Syncthing would send. It fails when a line of
// IgnoreFile cannot be used, because the files it means would be sent.
func Contents(ctx context.Context, dir string) (files int, size int64, err error) {
	rules, err := ReadIgnore(dir)
	if err != nil {
		return 0, 0, err
	}
	if len(rules.Bad) > 0 {
		p := rules.Problems()[0]
		return 0, 0, fmt.Errorf("%s, %s: %s", p.File, p.Reason, rules.Fix(dir))
	}
	ignored := rules.match()
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			if path == dir {
				return err
			}
			return nil // Syncthing reports it later
		case d.IsDir() && (d.Name() == marker || d.Name() == versions):
			return fs.SkipDir
		}
		rel, err := filepath.Rel(dir, path)
		switch {
		case err != nil:
			return err
		case ignored(rel) && d.IsDir():
			return fs.SkipDir
		case ignored(rel), rel == ownIgnores, !d.Type().IsRegular():
			return nil
		}
		if info, err := d.Info(); err == nil {
			files++
			size += info.Size()
		}
		return nil
	})
	return files, size, err
}
