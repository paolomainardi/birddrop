package syncing

import (
	"context"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, text string, parts ...string) {
	t.Helper()
	path := filepath.Join(parts...)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestParsePattern(t *testing.T) {
	for in, want := range map[string]string{
		"node_modules/": "node_modules", "/build": "/build", "*.log": "*.log", "a/**/b?": "a/**/b?", `\[id\].ts`: `\[id\].ts`, "#a#": `\#a#`, `\!x`: `\!x`,
	} {
		if got, err := ParsePattern(in); err != nil || got != want {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "/", "//x", "a//b", "./a", "../a", "!a", "(?d)a", "[ab]", "a]", "{a,b}", `a\`, `a\/b`, "a\x1b", "a\nb", "\xef\xbb\xbfa"} {
		if got, err := ParsePattern(in); err == nil {
			t.Errorf("%q passes as %q", in, got)
		}
	}
	for _, name := range []string{"[id].ts", "!a", "(?i)a", "#a", "a*{b}", `a\b`} {
		p, err := ParsePattern(LiteralPattern(name))
		if err != nil || !(Ignore{Patterns: []string{p}}).match()(name) {
			t.Errorf("%q: %q, %v", name, p, err)
		}
	}
}

func TestChangeIgnore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, IgnoreFile)
	write(t, "# mine\nnode_modules/\n[x", path)
	rules, err := ReadIgnore(dir)
	if err != nil || len(rules.Bad) != 1 || rules.Bad[0].Line != 3 {
		t.Fatalf("%+v, %v", rules, err)
	}
	if rules, err = rules.Change(dir, []string{"*.log", "node_modules"}, false); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != "# mine\nnode_modules/\n[x\n*.log\n" {
		t.Fatalf("%q", data)
	}
	if rules, err = rules.Change(dir, []string{"[x", "node_modules"}, true); err != nil || !slices.Equal(rules.Patterns, []string{"*.log"}) || len(rules.Bad) > 0 {
		t.Fatalf("%+v, %v", rules, err)
	}
	if data, _ := os.ReadFile(path); string(data) != "# mine\n*.log\n" {
		t.Fatalf("%q", data)
	}
	for _, b := range append(parseIgnore("a\x1b[2J").Problems(), FileProblem{Reason: parseIgnore("a\x1b[2J").Fix(dir)}) {
		if b.Reason == "" || strings.Contains(b.Reason, "\x1b") {
			t.Errorf("%q", b.Reason)
		}
	}
	// A link could name any file of this device.
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".old", path); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadIgnore(dir); err == nil {
		t.Error("a link is read")
	}
}

func TestIgnoresOfTheUserStay(t *testing.T) {
	const mine = "// mine\n!keep\n*.tmp\n"
	text := func(lines []string) string { return strings.Join(append(lines, ""), "\n") }
	with := text(withIgnores(mine, []string{"a"}))
	if !strings.HasSuffix(with, mine) || !strings.Contains(with, "\na\n") {
		t.Fatalf("%q", with)
	}
	if again := text(withIgnores(with, []string{"b"})); !strings.HasSuffix(again, mine) || strings.Contains(again, "\na\n") {
		t.Errorf("%q", again)
	}
	if got := text(withIgnores(with, nil)); got != mine {
		t.Errorf("%q", got)
	}
	if got := text(withIgnores(ignoreBegin+"\n"+mine, nil)); got != mine {
		t.Errorf("without the end: %q", got)
	}
}

func TestIgnoreFolder(t *testing.T) {
	s := newStore(t)
	work, inner, other := folder(t, "work"), folder(t, "work", "inner"), folder(t, "other")
	if err := s.Share("0123456789ab", work, Peer{"macbook", idB}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{work: true, "work": true, other: false} {
		if _, synced, err := s.IgnoreFolder(name); err != nil || synced != want {
			t.Errorf("%s: %v, %v", name, synced, err)
		}
	}
	if _, _, err := s.IgnoreFolder(inner); err == nil || !strings.Contains(err.Error(), "/work <pattern>`") {
		t.Errorf("inside: %v", err)
	}
}

// TestNoSyncWithoutRules keeps a new folder back while its rules cannot be
// given to Syncthing.
func TestNoSyncWithoutRules(t *testing.T) {
	dir := t.TempDir()
	write(t, "node_modules\n", dir, IgnoreFile)
	if err := os.Mkdir(filepath.Join(dir, ownIgnores), 0o755); err != nil { // in the way
		t.Fatal(err)
	}
	r := &runner{Engine: &Engine{Log: slog.New(slog.DiscardHandler)}}
	folders := []Folder{{ID: "0123456789ab", Path: dir}}
	if got := r.ignore(t.Context(), folders); len(got) != 0 {
		t.Fatal("it syncs without the rules")
	}
	write(t, "node_modules\ndist\n", dir, IgnoreFile)
	if got := r.ignore(t.Context(), folders); len(got) != 0 {
		t.Fatal("it syncs without the rules after they changed")
	}
	row := Status{Folder: dir, State: InSync}
	if row.addIgnores(t.Context(), true); row.State != Problem || row.Fix == "" {
		t.Errorf("%+v", row)
	}
	if err := os.Remove(filepath.Join(dir, ownIgnores)); err != nil {
		t.Fatal(err)
	}
	r.ignore(t.Context(), folders)
	if got := r.ignore(t.Context(), folders); len(got) != 1 {
		t.Error("it does not sync after the fix")
	}
}

// TestIgnoredFilesStay leaves files out with two real Syncthings.
func TestIgnoredFilesStay(t *testing.T) {
	ctx, a, b := twoDevices(t)
	root := os.Getenv("HOME")
	here, there := folder(t, "a", "code"), filepath.Join(root, "b", "code")
	files := []string{
		"keep.txt", "node_modules/x", "sub/node_modules/y", "build/top", "sub/build/deep", "a.log", "sub/b.log", "[id].ts", "i.ts",
		"docs/one/draft.md", "docs/draft.md", "#x#", "été.txt", "a,b(c)-^$.txt", "x1", "x12", "only/old.tmp",
	}
	for _, f := range files {
		write(t, f, here, f)
	}
	write(t, "// mine\n\n*.mine\n", here, ownIgnores) // the user wrote one before
	write(t, "x", here, "a.mine")
	write(t, "# built\nnode_modules/\n/build\n*.log\n\\[id\\].ts\ndocs/**/draft.md\n#x\n\\#x#\né?é.txt\na,b(c)-^$.txt\nx?\n[bad\n", here, IgnoreFile)

	rules, err := ReadIgnore(here)
	if err != nil || len(rules.Bad) != 1 {
		t.Fatalf("%+v, %v", rules, err)
	}
	if _, _, err := Contents(ctx, here); err == nil || !strings.Contains(err.Error(), "[bad") {
		t.Fatalf("a bad line would send files: %v", err)
	}
	if _, err := rules.Change(here, []string{"[bad"}, true); err != nil {
		t.Fatal(err)
	}
	count, _, err := Contents(ctx, here)
	if err != nil {
		t.Fatal(err)
	}

	own, err := a.Prepare(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := Request{ID: "0123456789ab", Name: "code", Dir: "code", From: Peer{"macbook", own}}
	answer, _, err := b.Ask(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Share(r.ID, here, Peer{"desktop", answer.SyncthingID}); err != nil {
		t.Fatal(err)
	}
	write(t, "mine", there, "node_modules", "mine")
	if _, err := b.Accept(r, there, true); err != nil {
		t.Fatal(err)
	}
	status := func(s, other *Store, me string) Status {
		rows, _, err := s.Status(ctx, func(_ context.Context, _, id string) (string, error) { return other.StateFor(me, id) }, nil)
		if err != nil || len(rows) != 1 {
			t.Fatalf("status: %+v, %v", rows, err)
		}
		return rows[0]
	}
	inSync := func() bool {
		return status(a, b, "macbook").State == InSync && status(b, a, "desktop").State == InSync
	}
	content := func(parts ...string) string { data, _ := os.ReadFile(filepath.Join(parts...)); return string(data) }
	hasRules := func(dir, pattern string) func() bool {
		return func() bool { return strings.Contains(content(dir, ownIgnores), "\n"+pattern+"\n") }
	}
	waitFor(t, "first sync", func() bool { return hasRules(there, "node_modules")() && content(there, "i.ts") != "" && inSync() })

	var db struct {
		LocalFiles int `json:"localFiles"`
	}
	st, _ := a.Load()
	if err := a.api(st.Identity.APIKey).get(ctx, "/rest/db/status", url.Values{"folder": {r.ID}}, &db); err != nil {
		t.Fatal(err)
	}
	if want := count - 1; db.LocalFiles != want { // a.mine: birdcp does not read the user's own rules
		t.Errorf("Syncthing has %d files, birdcp counted %d", db.LocalFiles, want)
	}
	var got []string
	_ = filepath.WalkDir(there, func(path string, d fs.DirEntry, _ error) error {
		if d.Name() == marker {
			return fs.SkipDir
		}
		if rel, _ := filepath.Rel(there, path); !d.IsDir() && rel != ownIgnores {
			got = append(got, rel)
		}
		return nil
	})
	want := []string{IgnoreFile, "i.ts", "keep.txt", "node_modules/mine", "only/old.tmp", "sub/build/deep", "x12"}
	if slices.Sort(got); !slices.Equal(got, want) {
		t.Errorf("arrived:\n%q, want\n%q", got, want)
	}

	// A rule for files that both have: nobody loses them, also when one device
	// changes or deletes its own.
	change := func(dir string, remove bool, patterns ...string) {
		t.Helper()
		rules, err := ReadIgnore(dir)
		if err == nil {
			_, err = rules.Change(dir, patterns, remove)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	change(there, false, "*.tmp", "i.ts")
	waitFor(t, "the rule from the other device", func() bool { return hasRules(here, "*.tmp")() && inSync() })
	write(t, "changed", here, "i.ts")
	if err := os.Remove(filepath.Join(there, "i.ts")); err != nil {
		t.Fatal(err)
	}
	write(t, "marker", here, "marker")
	waitFor(t, "marker", func() bool { return content(there, "marker") != "" && inSync() })
	if content(here, "i.ts") != "changed" || content(there, "i.ts") != "" {
		t.Error("an ignored change moved")
	}

	// The folder is deleted where it is empty for the user: the file here stays.
	if err := os.RemoveAll(filepath.Join(there, "only")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the deleted folder", func() bool { return status(a, b, "macbook").State == Problem })
	if p := status(a, b, "macbook").Problems; len(p) != 1 || p[0].File != "only" || !strings.Contains(p[0].Reason, "do not sync") {
		t.Errorf("problems: %+v", p)
	}
	if content(here, "only", "old.tmp") == "" {
		t.Fatal("an ignored file was deleted")
	}
	if err := os.RemoveAll(filepath.Join(here, "only")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the folder is deleted on both", inSync)

	// A bad line is a problem to report, and the other rules still work.
	write(t, content(here, IgnoreFile)+"{a,b}\n*.new\n", here, IgnoreFile)
	waitFor(t, "a bad line", func() bool { return hasRules(there, "*.new")() && status(b, a, "desktop").State == Problem })
	if s := status(b, a, "desktop"); !strings.Contains(s.Fix, "-remove '{a,b}'") {
		t.Errorf("%+v", s)
	}
	change(there, true, "{a,b}")

	// Without the file, everything syncs and the user's own rules are left.
	if err := os.Remove(filepath.Join(here, IgnoreFile)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "no rules", func() bool {
		return content(there, "node_modules", "x") != "" && content(here, "node_modules", "mine") != "" && content(there, "i.ts") == "changed" && inSync()
	})
	if got := content(here, ownIgnores); got != "// mine\n\n*.mine\n" {
		t.Errorf("the user's rules: %q", got)
	}
	if content(there, ownIgnores) != "" || content(there, "a.mine") != "" {
		t.Error("the user's rules did not hold")
	}
}
