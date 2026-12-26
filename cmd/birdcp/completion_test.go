package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func complete(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := run(t.Context(), append([]string{"__complete"}, args...), &out, &out); err != nil {
		t.Fatal(err)
	}
	var words []string
	for line := range strings.Lines(out.String()) {
		word, _, _ := strings.Cut(strings.TrimSpace(line), "\t")
		words = append(words, word)
	}
	return strings.Join(words, " ")
}

func TestComplete(t *testing.T) {
	setup(t)
	for _, tc := range []struct{ args, want string }{
		{"se", "service :files"},
		{"-", "-port -r"},
		{"a.txt|", "laptop: desktop: tablet: all: :files"},
		{"a.txt|desktop:|", "laptop: tablet: all:"},
		{"a.txt|desktop:|-r|", "laptop: tablet: all:"},
		{"a.txt|desktop|:|", "laptop: tablet: all:"}, // as bash splits it
		{"a.txt|desktop:|all:|", "laptop: tablet:"},
		{"-|", "laptop: desktop: tablet: all:"},
		{"-|desktop:dump.sql|", "laptop: tablet: all:"},
		{"-|desktop|:|dump.sql|", "laptop: tablet: all:"}, // as bash splits it
		{"sync|dir|", "laptop: desktop: tablet: :files"},
		{"a.txt|de", "desktop: :files"},
		{"-r|photos|de", "desktop: :files"},
		{"-port|", ""},
		{"-port|1|", ":files"},
		{"-port=1|a|de", "desktop: :files"},
		{"a.txt|b.txt|de", "desktop: :files"},
		{"devices|-", "-port"},
		{"service|", "install uninstall"},
		{"service|install|-n", "-no-clipboard -no-menu -no-notify -no-update-check"},
		{"receive|-inbox|", ":files"},
		{"receive|-no-notify|-m", "-max-size"},
		{"clip|de", "desktop:"},
		{"clip|-", "-port"},
		{"clip|desktop:|", ""},
		{"history|", "laptop: desktop: tablet:"},
		{"history|-", "-json -n"},
		{"history|-n|", ""},
		{"completion|", "bash fish zsh"},
		{"skill|", "install"},
		{"skill|install|-", "-f -path"},
		{"skill|install|-path|", ":files"},
		{"version|", ""},
	} {
		if got := complete(t, strings.Split(tc.args, "|")...); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.args, got, tc.want)
		}
	}
}

// TestCompletionInBash runs the real script in bash with a real binary.
func TestCompletionInBash(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}
	dir := t.TempDir()
	if out, err := exec.Command("go", "build", "-o", filepath.Join(dir, "birdcp"), ".").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	setup(t)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := `eval "$(birdcp completion bash)"
COMP_WORDS=(birdcp a.txt de); COMP_CWORD=2; _birdcp; echo "${COMPREPLY[*]}"
COMP_WORDS=(birdcp a.txt pho); COMP_CWORD=2; _birdcp; echo "files:${#COMPREPLY[@]}"`
	out, err := exec.Command(bash, "--norc", "-c", script).CombinedOutput()
	if err != nil || string(out) != "desktop:\nfiles:0\n" {
		t.Fatalf("%v: %q", err, out)
	}
}

// TestBashDoesNotRunNames presses Tab with a name that holds a command.
func TestBashDoesNotRunNames(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	dir := t.TempDir()
	names := "$(touch ran)\tfrom laptop\n`touch ran`\tfrom laptop\nmy notes\tfrom laptop\ndesktop:\tLinux\n:files\n"
	if err := os.WriteFile(filepath.Join(dir, "birdcp"), []byte("#!/bin/sh\ncat <<'END'\n"+names+"END\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	script, err := completions.ReadFile("completions/birdcp.bash")
	if err != nil {
		t.Fatal(err)
	}
	test := string(script) + `
COMP_WORDS=(birdcp sync accept ""); COMP_CWORD=3; _birdcp
for c in "${COMPREPLY[@]}"; do eval "printf '%s\n' $c"; done`
	cmd := exec.Command(bash, "-c", test)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if want := "$(touch ran)\n`touch ran`\nmy notes\ndesktop:\n"; err != nil || string(out) != want {
		t.Errorf("%v: %q, want %q", err, out, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("the name was run")
	}
}
