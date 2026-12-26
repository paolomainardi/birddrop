package main

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/paolomainardi/birdcp/internal/syncing"
	"github.com/paolomainardi/birdcp/internal/ui"
)

type ignoreOptions struct{ json, remove *bool }

func ignoreFlags(fs *flag.FlagSet) ignoreOptions {
	return ignoreOptions{
		json:   fs.Bool("json", false, "print the patterns as JSON, for scripts and agents"),
		remove: fs.Bool("remove", false, "remove the patterns instead of adding them"),
	}
}

type ignoreJSON struct {
	Folder   string                `json:"folder"`
	Patterns []string              `json:"patterns"`
	Problems []syncing.FileProblem `json:"problems,omitempty"`
	Fix      string                `json:"fix,omitempty"`
}

func runSyncIgnore(store *syncing.Store, args []string, stdout, stderr io.Writer) error {
	fs := newFlags("sync ignore [-json] [-remove] <folder> [pattern]...", stderr)
	opts := ignoreFlags(fs)
	args, err := parseMixed(fs, args)
	if err != nil {
		return err
	}
	if len(args) == 0 || *opts.remove && len(args) == 1 {
		fs.Usage()
		return errUsage
	}
	dir, synced, err := store.IgnoreFolder(args[0])
	if err != nil {
		return err
	}
	rules, err := syncing.ReadIgnore(dir)
	if err != nil {
		return err
	}
	names := args[1:]
	all := expanded(names)
	if len(names) > 0 {
		patterns := make([]string, len(names))
		for i, name := range names {
			if patterns[i] = name; *opts.remove && rules.Has(name) {
				continue // as the list shows it
			}
			patterns[i] = asPattern(dir, args[0], name)
			if _, err := syncing.ParsePattern(patterns[i]); err != nil {
				printError(ui.New(stderr), fmt.Errorf("%s: %w", ui.Clean(name), err))
				return errUsage
			}
			if *opts.remove && !rules.Has(patterns[i]) {
				if rules.Has(all) {
					return quoteError(dir, "-remove ", all)
				}
				return fmt.Errorf("%s is not in the list: run `birdcp sync ignore %s` to see it", ui.Clean(name), syncing.Quote(dir))
			}
		}
		if rules, err = rules.Change(dir, patterns, *opts.remove); err != nil {
			return err
		}
	}
	if *opts.json {
		out := ignoreJSON{Folder: dir, Patterns: append([]string{}, rules.Patterns...), Problems: rules.Problems(), Fix: rules.Fix(dir)}
		if err := json.MarshalWrite(stdout, out, jsontext.WithIndent("  ")); err != nil {
			return err
		}
		_, err := fmt.Fprintln(stdout)
		return err
	}
	u := ui.New(stdout)
	printIgnore(u, dir, rules)
	if len(names) == 0 {
		return nil
	}
	u.Line()
	if *opts.remove {
		u.Line("The files that the pattern left out sync again.")
	} else {
		u.Line("Files that are already on a device stay there.")
		if all != "" && !rules.Has(all) {
			problem, hint, _ := splitHint(quoteError(dir, "", all))
			u.Warn(problem)
			u.Hint(hint)
		}
	}
	if !synced {
		u.Hint("run `birdcp sync " + syncing.Quote(dir) + " <device>:` to sync the folder")
	} else if problem, hint, ok := splitHint(store.CheckService()); ok {
		u.Warn(problem)
		u.Hint(hint)
	}
	return nil
}

func printIgnore(u *ui.UI, dir string, rules syncing.Ignore) {
	folder := u.Bold(ui.Clean(shortDir(dir)))
	if len(rules.Patterns) == 0 {
		u.Line("Nothing is left out of ", folder, ".")
		if len(rules.Bad) == 0 {
			u.Hint("run `birdcp sync ignore " + syncing.Quote(dir) + " <pattern>`, for example with node_modules or '*.log'")
		}
	} else {
		u.Line("Left out of ", folder, ", on every device:")
		for _, p := range rules.Patterns {
			u.Line("  ", ui.Clean(p))
		}
	}
	for _, p := range rules.Problems() {
		u.Warn(p.File + ", " + ui.Clean(p.Reason))
	}
	if fix := rules.Fix(dir); fix != "" {
		u.Hint(ui.Clean(fix))
	}
}

// asPattern turns a path that the user or the shell wrote into a pattern.
func asPattern(dir, typedDir, name string) string {
	name = strings.TrimSuffix(name, "/") // from Tab completion
	path, err := filepath.Abs(name)
	if err != nil {
		return name
	}
	_, err = os.Lstat(path)
	exists := err == nil
	if !strings.Contains(name, "/") {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			exists = true
		}
		// A name such as [id].ts is not a list of characters.
		if _, err := syncing.ParsePattern(name); err != nil && exists {
			return syncing.LiteralPattern(name)
		}
		return name
	}
	if !exists && !filepath.IsAbs(name) && !strings.HasPrefix(name, "./") && !strings.HasPrefix(name, "../") {
		return name
	}
	typedDir, _ = filepath.Abs(typedDir) // it can go through a link
	for _, top := range []string{dir, typedDir} {
		if below, ok := strings.CutPrefix(path, top+"/"); ok && exists {
			return "/" + syncing.LiteralPattern(below)
		} else if ok {
			return "/" + below
		}
	}
	return name
}

// expanded returns "*.log" for the names of some .log files. The shell writes
// them in place of a pattern without quotes.
func expanded(names []string) string {
	if len(names) < 2 {
		return ""
	}
	ext := filepath.Ext(names[0])
	for _, name := range names {
		if _, err := os.Lstat(name); err != nil || ext == "" || filepath.Ext(name) != ext {
			return ""
		}
	}
	return "*" + ext
}

func quoteError(dir, option, pattern string) error {
	return fmt.Errorf("without quotes, the shell replaces %s with the names that are there now: run `birdcp sync ignore %s %s%s`", pattern, syncing.Quote(dir), option, syncing.Quote(pattern))
}

// ignoreCandidates offers the folders, then the names to leave out, or the
// patterns to remove.
func ignoreCandidates(words []string) []string {
	fs := newFlags("", io.Discard)
	opts := ignoreFlags(fs)
	args, err := parseMixed(fs, words)
	if err != nil {
		return nil
	}
	if len(args) == 0 {
		return append(syncCandidates("ignore"), completeFiles)
	}
	if !*opts.remove {
		return []string{completeFiles}
	}
	store, err := syncing.DefaultStore()
	if err != nil {
		return nil
	}
	dir, _, err := store.IgnoreFolder(args[0])
	if err != nil {
		return nil
	}
	rules, _ := syncing.ReadIgnore(dir)
	return rules.Patterns
}
