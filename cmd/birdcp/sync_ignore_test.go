package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncIgnore(t *testing.T) {
	setup(t)
	dir := filepath.Join(os.Getenv("HOME"), "project")
	if err := os.MkdirAll(filepath.Join(dir, "src", "gen"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.log", "b.log", "[id].ts"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	saved := func() string {
		data, _ := os.ReadFile(filepath.Join(dir, ".birdcpignore"))
		return strings.ReplaceAll(string(data), "\n", " ")
	}
	for _, tc := range []struct {
		args, says, saves string
		fails             bool
	}{
		{args: ".", says: "Nothing is left out"},
		{args: ". node_modules/ {a,b}", says: "one pattern for each name", fails: true}, // saves nothing
		{args: ". a.log b.log", says: "'*.log'", saves: "a.log b.log "},
		{args: ". -remove a.log b.log", says: "Nothing is left out"},
		{args: ". *.log node_modules/ [id].ts", says: "birdcp sync ", saves: `*.log node_modules \[id\].ts `},
		{args: ". -remove a.log b.log", says: "-remove '*.log'", saves: `*.log node_modules \[id\].ts `, fails: true},
		{args: ". -remove [id].ts nope", says: "nope is not in the list", saves: `*.log node_modules \[id\].ts `, fails: true},
		{args: ". -remove [id].ts *.log", says: "sync again", saves: "node_modules "},
		{args: ". src/gen " + dir + "/src/*.o ./new out/*.o", says: "/src/gen", saves: "node_modules /src/gen /src/*.o /new out/*.o "},
		{args: "-json .", says: `"/src/gen",`, saves: "node_modules /src/gen /src/*.o /new out/*.o "},
		{args: ". -remove", says: "Usage", saves: "node_modules /src/gen /src/*.o /new out/*.o ", fails: true},
	} {
		out, err := syncOut(t, append([]string{"ignore"}, strings.Fields(tc.args)...)...)
		if err != nil {
			out += err.Error()
		}
		if (err != nil) != tc.fails || !strings.Contains(out, tc.says) || saved() != tc.saves {
			t.Errorf("%s: saved %q, %v\n%s", tc.args, saved(), err, out)
		}
	}
	for _, name := range []string{"c.$(id)'x", "d.$(id)'x"} {
		if err := os.WriteFile(name, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if out, _ := syncOut(t, "ignore", ".", "c.$(id)'x", "d.$(id)'x"); !strings.Contains(out, `'*.$(id)'\''x'`) {
		t.Errorf("a name can run a command:\n%s", out)
	}
	if got := complete(t, "sync", "ignore", ".", "-remove", "/s"); got != "/src/gen /src/*.o" {
		t.Errorf("completion: %q", got)
	}
}
