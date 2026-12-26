package syncing

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Version is an old version of a file. Syncthing keeps it when another device
// changes or deletes the file.
type Version struct {
	// ID names the version also after the list changes.
	ID string `json:"version"`
	// Saved is when this content was written.
	Saved time.Time `json:"saved"`
	// Replaced is when the file was changed or deleted.
	Replaced time.Time `json:"replaced"`
	Size     int64     `json:"size"`
}

// Kept is a file with old versions, the newest first.
type Kept struct {
	Folder Folder
	// Name is the path below the folder, with "/".
	Name     string
	Versions []Version
}

// Path is where the file is, or was.
func (k Kept) Path() string { return filepath.Join(k.Folder.Path, filepath.FromSlash(k.Name)) }

// versionTag is how Syncthing writes the time in the name of a kept file:
// "notes.txt" becomes "notes~20261226-101500.txt".
const versionTag = "20060102-150405"

// errSyncOff also covers a Syncthing that is still starting.
var errSyncOff = errors.New("the sync does not run right now: run `birdcp sync list` to see why")

// Versions lists the files of a folder that can come back, the one replaced
// last first.
func (s *Store) Versions(ctx context.Context, f Folder) ([]Kept, error) {
	if err := s.CheckService(); err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(f.Path, marker)); err != nil {
		return nil, fmt.Errorf("%s is not there now: bring it back first", f.Path)
	}
	st, err := s.Load()
	if err != nil {
		return nil, err
	}
	api := s.api(st.Identity.APIKey)
	defer api.http.CloseIdleConnections()
	api.http.Timeout = time.Minute // it reads the whole folder of old versions
	var answer map[string][]struct {
		VersionTime time.Time `json:"versionTime"`
		ModTime     time.Time `json:"modTime"`
		Size        int64     `json:"size"`
	}
	if err := api.get(ctx, "/rest/folder/versions", url.Values{"folder": {f.ID}}, &answer); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errSyncOff
	}
	out := make([]Kept, 0, len(answer))
	for name, list := range answer {
		k := Kept{Folder: f, Name: name}
		for _, v := range list {
			// The time as Syncthing wrote it, so the ID survives a new time zone.
			k.Versions = append(k.Versions, Version{ID: v.VersionTime.Format(versionTag), Saved: v.ModTime, Replaced: v.VersionTime, Size: v.Size})
		}
		if len(k.Versions) > 0 {
			slices.SortFunc(k.Versions, func(a, b Version) int { return b.Replaced.Compare(a.Replaced) })
			out = append(out, k)
		}
	}
	SortKept(out)
	return out, nil
}

// SortKept puts the file replaced last first.
func SortKept(list []Kept) {
	slices.SortFunc(list, func(a, b Kept) int {
		return cmp.Or(b.Versions[0].Replaced.Compare(a.Versions[0].Replaced), strings.Compare(a.Path(), b.Path()))
	})
}

// Restore brings a version back. The file that is there now becomes a version
// too, and undo is its ID.
//
// Syncthing can restore too, but it moves the file away before it looks for the
// wanted version, and it can replace a version or a file saved at that moment.
func (s *Store) Restore(ctx context.Context, k Kept, v Version) (undo string, err error) {
	st, err := s.Load()
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(k.Folder.Path)
	if err != nil {
		return "", err
	}
	defer root.Close()
	before, err := archive(root, k.Name)
	if err != nil {
		return "", err
	}
	err = root.MkdirAll(path.Dir(k.Name), 0o777) // less the umask, as for any new folder
	if err == nil {
		err = takeOut(root, versionPath(k.Name, v.ID), k.Name)
	}
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			err = fmt.Errorf("this version is not there any more: run `birdcp sync restore %s` to see the others", Quote(k.Path()))
		}
		return "", before.undo(root, k.Name, err)
	}
	before.differ(root, k.Name)
	api := s.api(st.Identity.APIKey)
	defer api.http.CloseIdleConnections()
	s.look(ctx, api, k.Folder, k.Name)
	return before.id, nil
}

// versionPath is where a version of a file is, below the folder.
func versionPath(name, id string) string {
	ext := path.Ext(name)
	return path.Join(versions, strings.TrimSuffix(name, ext)+"~"+id+ext)
}

// look tells Syncthing about changed files. It would find them too, but later.
func (s *Store) look(ctx context.Context, api *api, f Folder, names ...string) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_ = api.do(ctx, http.MethodPost, "/rest/db/scan", url.Values{"folder": {f.ID}, "sub": names}, nil, nil)
}

// archived is a file that moved to the old versions. It is empty when there
// was no file.
type archived struct {
	path, id string
	info     fs.FileInfo
}

// archive moves a file to the old versions, where Syncthing finds it.
func archive(root *os.Root, name string) (archived, error) {
	if err := checkParents(root, name); err != nil {
		return archived{}, err
	}
	info, err := root.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return archived{}, nil
	case err != nil:
		return archived{}, err
	case info.IsDir():
		return archived{}, fmt.Errorf("%s is a folder now: move it away first", name)
	case !info.Mode().IsRegular():
		return archived{}, fmt.Errorf("%s is a link now, and sync keeps no copy of links: move it away first", name)
	}
	if err := root.MkdirAll(path.Join(versions, path.Dir(name)), 0o700); err != nil {
		return archived{}, err
	}
	for {
		// A second that has passed: Syncthing uses the current one, and would
		// replace a version with the same name.
		out := archived{id: time.Now().Add(-time.Second).Format(versionTag), info: info}
		out.path = versionPath(name, out.id)
		// The empty file takes the name, and the file replaces it in one step:
		// an editor that saves at the same time loses nothing.
		f, err := root.OpenFile(out.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, fs.ErrExist) {
			time.Sleep(100 * time.Millisecond) // the next second keeps the order
			continue
		}
		if err != nil {
			return archived{}, err
		}
		f.Close()
		if err := root.Rename(name, out.path); err != nil {
			_ = root.Remove(out.path)
			return archived{}, err
		}
		return out, nil
	}
}

// undo puts the file back after a failure, and returns why it failed.
func (a archived) undo(root *os.Root, name string, why error) error {
	if a.path == "" {
		return why
	}
	if err := takeOut(root, a.path, name); err != nil {
		return fmt.Errorf("%w. The file that was there is in %s", why, filepath.Join(root.Name(), a.path))
	}
	return why
}

// differ makes sure that Syncthing sees another content under the same name:
// it does not read a file with the size and the time it knows.
func (a archived) differ(root *os.Root, name string) {
	now, err := root.Lstat(name)
	if err != nil || a.info == nil || now.Size() != a.info.Size() || now.ModTime().Sub(a.info.ModTime()).Abs() > 2*time.Second {
		return
	}
	_ = root.Chtimes(name, time.Now(), time.Now())
}

// checkParents refuses a file below a link: it is not in the synced folder.
func checkParents(root *os.Root, name string) error {
	for i, c := range name {
		if c != '/' {
			continue
		}
		info, err := root.Lstat(name[:i])
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is not a folder any more: move it away first", name[:i])
		}
	}
	return nil
}

// takeOut gives an archived file a name in the folder. It never replaces a file
// that is there.
func takeOut(root *os.Root, saved, name string) error {
	err := root.Link(saved, name)
	if err == nil {
		return root.Remove(saved)
	}
	if errors.Is(err, fs.ErrExist) {
		return err
	}
	// Some disks have no hard links, for example with exFAT.
	switch _, err := root.Lstat(name); {
	case err == nil:
		return fs.ErrExist
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	return root.Rename(saved, name)
}

// Locate returns the synced folder that holds a path, and the name below it,
// "." for the folder itself. The file and the folders around it can be gone.
func (st State) Locate(file string) (f Folder, name string, ok bool) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return Folder{}, "", false
	}
	dir, name := realParent(abs), "."
	for {
		if f, ok := st.only(func(f Folder) bool { return same(f.Path, dir) || realParent(f.Path) == dir }); ok {
			return f, filepath.ToSlash(name), true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return Folder{}, "", false
		}
		dir, name = parent, filepath.Join(filepath.Base(dir), name)
	}
}

// realParent follows the links in the part of a path that exists. It does not
// follow the last name: a link can be where a file was.
func realParent(path string) string {
	dir, rest := filepath.Dir(path), filepath.Base(path)
	for {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(resolved, rest)
		}
		dir, rest = filepath.Dir(dir), filepath.Join(filepath.Base(dir), rest)
	}
}

// ValidPath reports whether name can be a file below a synced folder.
func ValidPath(name string) bool {
	first, _, _ := strings.Cut(name, "/")
	return name != "." && len(name) <= 4096 && filepath.IsLocal(name) && path.Clean(name) == name &&
		utf8.ValidString(name) && !strings.ContainsRune(name, 0) && first != versions && first != marker
}

// KeptAnswer says when the versions of a file were replaced, the newest first.
// It never has their content.
type KeptAnswer struct {
	Replaced []time.Time `json:"replaced"`
}

// ErrNotShared means that a folder does not sync with the device that asks.
var ErrNotShared = errors.New("this folder does not sync with you")

// VersionsFor says which versions of a file are here, to a device that syncs
// the folder.
func (s *Store) VersionsFor(ctx context.Context, device, id, name string) (KeptAnswer, error) {
	answer := KeptAnswer{Replaced: []time.Time{}}
	if !ValidPath(name) {
		return answer, ErrInvalid
	}
	st, err := s.Load()
	if err != nil {
		return answer, err
	}
	f, ok := st.Folder(id)
	if !ok || !f.Has(device) {
		return answer, ErrNotShared
	}
	list, err := s.Versions(ctx, *f)
	if err != nil {
		return answer, err
	}
	if i := slices.IndexFunc(list, func(k Kept) bool { return k.Name == name }); i >= 0 {
		for _, v := range list[i].Versions {
			answer.Replaced = append(answer.Replaced, v.Replaced)
		}
	}
	return answer, nil
}
