package syncing

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// IgnoreFile holds the names to leave out of a synced folder, one on each
// line. It syncs like any other file, so all devices follow the same rules.
const IgnoreFile = ".birdcpignore"

// ownIgnores is where Syncthing reads its rules. It never syncs this file, and
// the user can have written one.
const ownIgnores = ".stignore"

// The lines of birdcp in ownIgnores are between these two. The others belong
// to the user.
const (
	ignoreBegin = "// birdcp: from " + IgnoreFile + ". Change that file and not these lines."
	ignoreEnd   = "// birdcp: end"
)

const maxIgnoreFile = 64 << 10

// Ignore is what IgnoreFile says.
type Ignore struct {
	Patterns []string
	// Bad are the lines that cannot be used. The others still count.
	Bad []BadPattern
	// text is the whole file, with the comments.
	text string
}

// BadPattern is a line of IgnoreFile that cannot be used.
type BadPattern struct {
	Line   int
	Text   string
	Reason string
}

// printable is false for text that could control the terminal. It can come from
// another device.
func (b BadPattern) printable() bool {
	return !strings.ContainsFunc(b.Text, func(c rune) bool { return !unicode.IsPrint(c) })
}

// Problems are the bad lines, for the user.
func (i Ignore) Problems() []FileProblem {
	var out []FileProblem
	for _, b := range i.Bad {
		where := fmt.Sprintf("line %d", b.Line)
		if b.printable() {
			where += ", " + b.Text
		}
		out = append(out, FileProblem{File: IgnoreFile, Reason: where + ": " + b.Reason})
	}
	return out
}

// Fix is what the user does about the first bad line.
func (i Ignore) Fix(dir string) string {
	if len(i.Bad) == 0 {
		return ""
	}
	if !i.Bad[0].printable() {
		return fmt.Sprintf("correct line %d of %s", i.Bad[0].Line, filepath.Join(dir, IgnoreFile))
	}
	return "run `birdcp sync ignore " + Quote(dir) + " -remove " + Quote(i.Bad[0].Text) + "`, or correct the line in " + IgnoreFile
}

// ReadIgnore reads the rules of a folder. A folder without the file has none.
func ReadIgnore(dir string) (Ignore, error) {
	path := filepath.Join(dir, IgnoreFile)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Ignore{}, nil
	}
	if err != nil {
		return Ignore{}, err
	}
	// The file can come from another device: a link could name any file here.
	if !info.Mode().IsRegular() || info.Size() > maxIgnoreFile {
		return Ignore{}, fmt.Errorf("%s is not a text file with patterns: remove it", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Ignore{}, err
	}
	return parseIgnore(string(data)), nil
}

func parseIgnore(text string) Ignore {
	out := Ignore{text: text}
	n, known := 0, map[string]bool{}
	for line := range strings.Lines(text) {
		n++
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		pattern, err := ParsePattern(line)
		if err != nil {
			out.Bad = append(out.Bad, BadPattern{n, line, err.Error()})
		} else if !known[pattern] {
			known[pattern] = true
			out.Patterns = append(out.Patterns, pattern)
		}
	}
	return out
}

// ParsePattern checks one pattern and returns it as birdcp saves it. One
// pattern Syncthing does not understand stops the whole folder, so only what
// is known to work passes.
func ParsePattern(text string) (string, error) {
	p := strings.TrimSpace(text)
	switch {
	case strings.HasPrefix(p, "!"):
		return "", errors.New(`a pattern cannot start with "!". Write "\!" for a name that does`)
	case strings.HasPrefix(p, "(?"):
		return "", errors.New(`a pattern cannot start with "(?"`)
	case strings.HasPrefix(p, "#"):
		p = `\` + p // alone it is a comment
	}
	escaped := false
	for _, c := range p {
		switch {
		case c < ' ' || c == 0x7f || c == '\ufffd' || c == '\ufeff':
			return "", errors.New("it has a character that cannot be used")
		case escaped:
			if c == '/' {
				return "", errors.New(`"\" cannot be before "/"`)
			}
			escaped = false
		case c == '\\':
			escaped = true
		case strings.ContainsRune("[]{}", c):
			return "", fmt.Errorf(`write "\%c" for a name with %c. Lists such as [ab] or {a,b} need one pattern for each name`, c, c)
		}
	}
	if escaped {
		return "", errors.New(`it ends with "\"`)
	}
	// Syncthing would keep the folder itself, without its files.
	p = strings.TrimSuffix(p, "/")
	for part := range strings.SplitSeq(strings.TrimPrefix(p, "/"), "/") {
		if part == "" || part == "." || part == ".." {
			return "", errors.New(`it matches nothing. Write a name, or "/name" for one at the top of the folder`)
		}
	}
	return p, nil
}

// LiteralPattern matches a name as it is, also with special characters in it.
func LiteralPattern(name string) string {
	var out strings.Builder
	for i, c := range name {
		if strings.ContainsRune(`\[]{}*?`, c) || i == 0 && strings.ContainsRune("!#(", c) {
			out.WriteByte('\\')
		}
		out.WriteRune(c)
	}
	return out.String()
}

// match is a pattern as birdcp uses it to count the files. Syncthing applies
// the pattern itself.
func (i Ignore) match() func(rel string) bool {
	var all []*regexp.Regexp
	for _, p := range i.Patterns {
		all = append(all, compile(p))
	}
	return func(rel string) bool {
		return rel != "." && rel != IgnoreFile && slices.ContainsFunc(all, func(re *regexp.Regexp) bool { return re.MatchString(rel) })
	}
}

func compile(pattern string) *regexp.Regexp {
	expr := "(?s)^"
	if runtime.GOOS == "darwin" {
		expr = "(?is)^" // as Syncthing does there
	}
	pattern, top := strings.CutPrefix(pattern, "/")
	if !top {
		pattern = strings.TrimPrefix(pattern, "**/")
		expr += "(.*/)?"
	}
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; {
		case strings.HasPrefix(pattern[i:], "/**/"):
			// Also no folder at all. Syncthing does that only for some patterns,
			// so the count can miss a few files.
			expr += "/(.*/)?"
			i += 3
		case strings.HasPrefix(pattern[i:], "**"):
			expr += ".*"
			i++
		case c == '*':
			expr += "[^/]*"
		case c == '?':
			expr += "[^/]"
		case c == '\\':
			i++
			fallthrough
		default:
			// Whole characters, because a part of one cannot be quoted.
			end := i + 1
			for end < len(pattern) && pattern[end]&0xc0 == 0x80 {
				end++
			}
			expr += regexp.QuoteMeta(pattern[i:end])
			i = end - 1
		}
	}
	return regexp.MustCompile(expr + "(/.*)?$")
}

// Has reports whether a pattern is in the file, also one that cannot be used.
func (i Ignore) Has(pattern string) bool {
	parsed, err := ParsePattern(pattern)
	return err == nil && slices.Contains(i.Patterns, parsed) ||
		slices.ContainsFunc(i.Bad, func(b BadPattern) bool { return b.Text == pattern })
}

// Change adds patterns to the file of a folder or removes them, and returns
// what it says after that. It keeps the comments.
func (i Ignore) Change(dir string, patterns []string, remove bool) (Ignore, error) {
	text := i.text
	if remove {
		var kept strings.Builder
		for line := range strings.Lines(text) {
			one := parseIgnore(line)
			if !slices.ContainsFunc(patterns, one.Has) {
				kept.WriteString(line)
			}
		}
		text = kept.String()
	} else {
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		for _, p := range patterns {
			p, err := ParsePattern(p)
			if err != nil {
				return i, err
			}
			if !slices.Contains(i.Patterns, p) {
				i.Patterns = append(i.Patterns, p)
				text += p + "\n"
			}
		}
	}
	if len(text) > maxIgnoreFile {
		return i, errors.New("these are too many patterns: use one with *, in quotes, for many names")
	}
	// Another device can have changed the file in the meantime.
	if now, err := ReadIgnore(dir); err != nil || now.text != i.text {
		return i, cmp.Or(err, fmt.Errorf("%s has just changed: run the command again", IgnoreFile))
	}
	if err := saveIgnore(filepath.Join(dir, IgnoreFile), text); err != nil {
		return i, err
	}
	return ReadIgnore(dir)
}

// IgnoreFolder returns the folder whose rules the user means, by its path or
// its name. It may not sync yet.
func (s *Store) IgnoreFolder(name string) (dir string, synced bool, err error) {
	st, err := s.Load()
	if err != nil {
		return "", false, err
	}
	path, err := realPath(name)
	if _, known := st.Find(name); err != nil || known {
		f, err := st.Lookup(name)
		if err != nil {
			return "", false, err
		}
		if _, err := os.Stat(f.Path); err != nil {
			return "", false, fmt.Errorf("%s is not there now: bring it back first", f.Path)
		}
		return f.Path, true, nil
	}
	for _, f := range st.Folders {
		if within(path, f.Path) {
			return "", false, fmt.Errorf("%s is inside a synced folder, which has the patterns for everything in it: run `birdcp sync ignore %s <pattern>`", name, Quote(f.Path))
		}
	}
	dir, err = s.checkFolder(st, name)
	return dir, false, err
}

// saveIgnore replaces the file at once, so that no half list ever syncs. An
// empty one goes away.
func saveIgnore(path, text string) error {
	if strings.TrimSpace(text) == "" {
		return os.Remove(path)
	}
	mode := fs.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	// Syncthing leaves out the files that start with ".syncthing.".
	tmp, err := os.CreateTemp(filepath.Dir(path), ".syncthing.birdcp-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = io.WriteString(tmp, text)
	if err := errors.Join(err, tmp.Chmod(mode), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ignoresTake is how long the engine can need to use new rules.
const ignoresTake = 3 * time.Second

// addIgnores reports the rules that are not used in the status of a folder.
func (row *Status) addIgnores(ctx context.Context, running bool) {
	if _, err := os.ReadDir(row.Folder); err != nil {
		return // reported already
	}
	rules, err := ReadIgnore(row.Folder)
	problems, fix := rules.Problems(), rules.Fix(row.Folder)
	switch {
	case err != nil:
		problems = []FileProblem{{File: IgnoreFile, Reason: "it cannot be read, so its patterns are not used"}}
		fix = "make " + IgnoreFile + " a text file that you can read, or remove it"
	case running:
		for end := time.Now().Add(ignoresTake); ; time.Sleep(lookEvery / 4) {
			old, want, err := wantedIgnores(row.Folder)
			if err == nil && old == want || ctx.Err() != nil {
				break
			}
			if time.Now().After(end) {
				problems = append(problems, FileProblem{File: IgnoreFile, Reason: "birdcp cannot write " + ownIgnores + " next to it, so its patterns are not used"})
				fix = cmp.Or(fix, "check the free space, and who owns "+Quote(filepath.Join(row.Folder, ownIgnores)))
				break
			}
		}
	}
	if len(problems) == 0 {
		return
	}
	row.Problems = append(row.Problems, problems...)
	if row.Fix == "" {
		row.Fix = fix
	}
	if row.State == InSync || row.State == Starting {
		row.State = Problem
	}
}

// withIgnores puts the patterns before the lines the user wrote for Syncthing,
// and replaces the ones of an earlier time.
func withIgnores(old string, patterns []string) []string {
	var out []string
	if len(patterns) > 0 {
		// The first line that matches counts: no pattern can stop the rules
		// from reaching the other devices.
		out = append([]string{ignoreBegin, "!/" + IgnoreFile}, patterns...)
		out = append(out, ignoreEnd)
	}
	var lines []string
	for line := range strings.Lines(old) {
		lines = append(lines, strings.TrimRight(line, "\r\n"))
	}
	if i := slices.Index(lines, ignoreBegin); i >= 0 {
		end := i // without an end, the other lines can be the user's
		if n := slices.Index(lines[i:], ignoreEnd); n > 0 {
			end = i + n
		}
		lines = slices.Delete(lines, i, end+1)
	}
	return append(out, lines...)
}

// ignoring is what the engine knows about the rules of a folder: the files as
// it saw them last, and as they were when it gave them to Syncthing.
type ignoring struct{ seen, done, err string }

// ignore gives the rules of each folder to Syncthing. It returns the folders
// that can sync: a new one waits until its rules are there, because everything
// they leave out would sync.
func (r *runner) ignore(ctx context.Context, folders []Folder) []Folder {
	now := map[string]ignoring{}
	var ready []Folder
	for _, f := range folders {
		was, runs := r.ignoring[f.Path], r.runs(f)
		seen := stamp(filepath.Join(f.Path, IgnoreFile)) + stamp(filepath.Join(f.Path, ownIgnores))
		// An editor can remove a file and write it again. This is not a reason
		// to drop the rules in between.
		if seen != was.done && (!runs || seen == was.seen) {
			if err := r.giveIgnores(ctx, f); err == nil {
				was.done, was.err = seen, ""
			} else if was.err != err.Error() {
				was.err = err.Error()
				r.Log.Warn("cannot leave files out of a folder", "reason", err)
			}
		}
		if was.err == "" || runs {
			ready = append(ready, f)
		}
		was.seen = seen
		now[f.Path] = was
	}
	r.ignoring = now
	return ready
}

// runs reports whether Syncthing has the folder already.
func (r *runner) runs(f Folder) bool {
	return r.child != nil && slices.ContainsFunc(r.child.config.Folders, func(o folderXML) bool { return o.ID == f.ID })
}

func stamp(path string) string {
	info, err := os.Lstat(path)
	if err != nil {
		return "none;"
	}
	return fmt.Sprintf("%d %d %s;", info.ModTime().UnixNano(), info.Size(), info.Mode())
}

func (r *runner) giveIgnores(ctx context.Context, f Folder) error {
	path := filepath.Join(f.Path, ownIgnores)
	old, text, err := wantedIgnores(f.Path)
	switch {
	case err != nil:
		if _, errDir := os.ReadDir(f.Path); errDir != nil {
			return nil // Syncthing cannot read the folder either, and reports it
		}
		return err
	case text == old:
		return nil
	case !r.runs(f):
		return saveIgnore(path, text)
	}
	api := r.Store.api(r.child.config.GUI.APIKey)
	defer api.http.CloseIdleConnections()
	lines := []string{} // an empty list removes the file
	if text != "" {
		lines = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	}
	// It fails while Syncthing starts. The next step tries again.
	return api.do(ctx, http.MethodPost, "/rest/db/ignores", url.Values{"folder": {f.ID}}, map[string][]string{"ignore": lines}, nil)
}

// wantedIgnores returns what ownIgnores holds, and what it should hold.
func wantedIgnores(dir string) (old, want string, err error) {
	rules, err := ReadIgnore(dir)
	if err != nil {
		return "", "", err
	}
	path := filepath.Join(dir, ownIgnores)
	if info, err := os.Stat(path); err == nil && !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("%s is not a file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", "", err
	}
	if !utf8.Valid(data) { // it would not survive the way to Syncthing
		return "", "", fmt.Errorf("%s is not UTF-8", path)
	}
	old = string(data)
	if len(rules.Patterns) == 0 && !strings.Contains(old, ignoreBegin) {
		return old, old, nil // only the user's, or none
	}
	return old, strings.Join(append(withIgnores(old, rules.Patterns), ""), "\n"), nil
}
