package syncing

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// Phase is what a folder is doing with one device.
type Phase string

const (
	// InSync means both devices have the same files.
	InSync Phase = "in-sync"
	// Syncing means files are moving, in either direction.
	Syncing Phase = "syncing"
	// Asked means the user has not answered on the other device.
	Asked Phase = "waiting"
	// Offline means the other device cannot be reached.
	Offline Phase = "offline"
	// NotShared means the other device declined or stopped the sync.
	NotShared Phase = "not-shared"
	// Starting means the devices know each other and are connecting.
	Starting Phase = "starting"
	// Problem means some files, or the whole folder, cannot sync.
	Problem Phase = "problem"
)

// FileProblem is a file that cannot sync.
type FileProblem struct {
	File   string `json:"file"`
	Reason string `json:"reason"`
}

// Status is a folder and one device it syncs with.
type Status struct {
	ID     string `json:"id"`
	Folder string `json:"folder"`
	Device string `json:"device"`
	State  Phase  `json:"state"`
	// Percent is how much both devices have, while syncing.
	Percent int `json:"percent"`
	// Left is how many bytes still have to move.
	Left     int64         `json:"left"`
	Files    int           `json:"files"`
	Size     int64         `json:"size"`
	Problems []FileProblem `json:"problems,omitempty"`
	// Fix is the next step, when the user has to do something.
	Fix string `json:"fix,omitempty"`
}

// Scan makes Syncthing look at a folder now, and waits for it. Without it, a
// change of the last second can be missing from the status.
func (s *Store) Scan(ctx context.Context, id string) error {
	st, err := s.Load()
	if err != nil {
		return err
	}
	api := s.api(st.Identity.APIKey)
	defer api.http.CloseIdleConnections()
	api.http.Timeout = 0 // as long as the folder needs
	return api.do(ctx, http.MethodPost, "/rest/db/scan", url.Values{"folder": {id}}, nil, nil)
}

// AskDevice asks a device where a folder stands there.
type AskDevice func(ctx context.Context, device, id string) (string, error)

// Status looks at the folders with every device they sync with. keep chooses
// which ones, and nil means all. problem stops all folders on this device.
func (s *Store) Status(ctx context.Context, ask AskDevice, keep func(Status) bool) (rows []Status, problem, err error) {
	st, err := s.Load()
	if err != nil {
		return nil, nil, err
	}
	var ids []string
	for _, f := range st.Folders {
		for _, p := range f.Peers {
			row := Status{ID: f.ID, Folder: f.Path, Device: p.Device}
			if keep == nil || keep(row) {
				rows, ids = append(rows, row), append(ids, p.SyncthingID)
			}
		}
	}
	if len(rows) == 0 {
		return nil, nil, nil
	}
	if _, problem = Installed(ctx); problem == nil {
		problem = s.CheckService()
	}
	api := s.api(st.Identity.APIKey)
	defer api.http.CloseIdleConnections()
	var conns struct {
		Connections map[string]struct {
			Connected bool `json:"connected"`
		} `json:"connections"`
	}
	// It fails while Syncthing starts. Then nothing is connected yet.
	_ = api.get(ctx, "/rest/system/connections", nil, &conns)
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() { api.fill(ctx, &rows[i], id, conns.Connections[id].Connected, ask) })
	}
	wg.Wait()
	for i := range rows {
		wg.Go(func() { rows[i].addIgnores(ctx, problem == nil) })
	}
	wg.Wait()
	return rows, problem, nil
}

func (a *api) fill(ctx context.Context, row *Status, syncthingID string, connected bool, ask AskDevice) {
	var here struct {
		State       string `json:"state"`
		Error       string `json:"error"`
		GlobalFiles int    `json:"globalFiles"`
		GlobalBytes int64  `json:"globalBytes"`
		NeedBytes   int64  `json:"needBytes"`
		NeedItems   int    `json:"needTotalItems"`
		PullErrors  int    `json:"pullErrors"`
	}
	folder := url.Values{"folder": {row.ID}}
	errHere := a.get(ctx, "/rest/db/status", folder, &here)
	row.Files, row.Size = here.GlobalFiles, here.GlobalBytes

	if here.Error != "" {
		reason, fix := explain(here.Error, row.Folder)
		row.State, row.Problems, row.Fix = Problem, []FileProblem{{File: row.Folder, Reason: reason}}, fix
		return
	}
	var there struct {
		RemoteState string `json:"remoteState"`
		NeedBytes   int64  `json:"needBytes"`
		NeedItems   int    `json:"needItems"`
		NeedDeletes int    `json:"needDeletes"`
	}
	errThere := a.get(ctx, "/rest/db/completion", url.Values{"folder": {row.ID}, "device": {syncthingID}}, &there)
	if errHere != nil || errThere != nil || !connected || there.RemoteState != "valid" {
		// Syncthing cannot tell a device that is off from one whose user did
		// not accept. birdcp on the other device can.
		state, err := ask(ctx, row.Device, row.ID)
		switch {
		case err != nil:
			row.State = Offline
		case state == Waiting:
			row.State, row.Fix = Asked, "on "+row.Device+", run `birdcp sync accept`"
		case state == Accepted:
			row.State = Starting
		default:
			row.State, row.Fix = NotShared, "run `birdcp sync stop "+Quote(row.Folder)+"`, or ask again with `birdcp sync "+Quote(row.Folder)+" "+row.Device+":`"
		}
		return
	}
	if here.PullErrors > 0 {
		var list struct {
			Errors []struct {
				Path  string `json:"path"`
				Error string `json:"error"`
			} `json:"errors"`
		}
		_ = a.get(ctx, "/rest/folder/errors", folder, &list)
		for _, e := range list.Errors {
			reason, _ := explain(e.Error, row.Folder)
			row.Problems = append(row.Problems, FileProblem{File: e.Path, Reason: reason})
		}
		if len(row.Problems) > 0 {
			row.State = Problem
			return
		}
	}
	row.Left = here.NeedBytes + there.NeedBytes
	if here.NeedItems+there.NeedItems+there.NeedDeletes == 0 && here.State == "idle" {
		row.State, row.Percent = InSync, 100
		return
	}
	row.State = Syncing
	if row.Size > 0 {
		row.Percent = int(max(0, min(99, 100-row.Left*100/row.Size)))
	}
}

// explain says Syncthing's most common errors in words that help. fix is the
// next step when the whole folder is affected.
func explain(reason, folder string) (text, fix string) {
	has := func(parts ...string) bool {
		return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(reason, p) })
	}
	switch {
	case has("uses different upper or lowercase"):
		return "another file has the same name in upper or lower case: rename one of them", ""
	case has("path missing", "marker missing"):
		return "the folder is not there, so nothing is synced or deleted",
			"bring it back, or run `birdcp sync stop " + Quote(folder) + "` if you removed it on purpose"
	case has("contains ignored files"):
		return "it was deleted on the other device, but still has files here that do not sync: delete it here too, after you move the files you need", ""
	case has("no space left", "insufficient space"):
		return "the disk is full", "free some space"
	case has("permission denied", "operation not permitted"):
		fix := "check who owns the folder and its files"
		if runtime.GOOS == "darwin" {
			fix = "allow it in System Settings > Privacy & Security > Files and Folders, or check who owns the folder"
		}
		return "birdcp has no permission to use it", fix
	}
	return reason, ""
}

// Quote writes a path or a name so that it can be pasted in a shell, as the
// last arguments of a command.
func Quote(arg string) string {
	const plain = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-+:@~"
	quoted := arg
	if arg == "" || strings.Trim(arg, plain) != "" {
		quoted = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}
	if strings.HasPrefix(arg, "-") {
		return "-- " + quoted // not an option
	}
	return quoted
}

// api talks to birdcp's own Syncthing through a socket only the user can open.
type api struct {
	http *http.Client
	key  string
}

func (s *Store) api(key string) *api {
	return &api{key: key, http: &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", s.socket())
		}},
	}}
}

func (a *api) get(ctx context.Context, path string, query url.Values, out any) error {
	return a.do(ctx, http.MethodGet, path, query, nil, out)
}

// do sends in as JSON and reads the answer into out. Both can be nil.
func (a *api) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	var body bytes.Buffer
	if in != nil {
		if err := json.MarshalWrite(&body, in); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://syncthing"+path+"?"+query.Encode(), &body)
	if err != nil {
		return err
	}
	req.Header.Set("X-API-Key", a.key)
	resp, err := a.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
		return fmt.Errorf("syncthing answered %s: %s", resp.Status, bytes.TrimSpace(text))
	}
	if out == nil {
		return nil
	}
	// A folder with very many old versions has a long answer.
	return json.UnmarshalRead(io.LimitReader(resp.Body, 256<<20), out)
}
