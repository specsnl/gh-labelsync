package main

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/specsnl/gh-labelsync/internal/cmd"
	"github.com/specsnl/gh-labelsync/internal/labelsync"
)

const (
	agentsPage       = "AGENTS.md"
	commandsPage     = "docs/content/docs/usage/commands.md"
	overviewPage     = "docs/content/docs/architecture/overview.md"
	dependenciesPage = "docs/content/docs/architecture/library-decisions.md"
)

// Every command has a section in the command reference, and every section is a
// command that exists.
func TestDocs_Commands(t *testing.T) {
	page := readFile(t, commandsPage)

	var want []string

	for _, c := range cmd.NewRootCmd(cmd.NewApp(labelsync.AppName)).Commands() {
		want = append(want, c.CommandPath())

		for _, sub := range c.Commands() {
			if text := section(t, commandsPage, "### `"+c.CommandPath()+"`"); !strings.Contains(text, sub.CommandPath()) {
				t.Errorf("%s doesn't mention `%s` under `%s`", commandsPage, sub.CommandPath(), c.CommandPath())
			}
		}
	}

	assertSameNames(t, commandsPage, want, submatches("(?m)^### `(labelsync [^`]+)`$", page))
}

// Every flag is in the section of the command that defines it, and the flags in
// a table exist.
func TestDocs_Flags(t *testing.T) {
	root := cmd.NewRootCmd(cmd.NewApp(labelsync.AppName))

	global := section(t, commandsPage, "## Global flags")

	assertSameNames(t, commandsPage+" under Global flags", flagNames(root.PersistentFlags().FlagUsages()), tableFlags(global))

	for _, name := range flagNames(root.LocalNonPersistentFlags().FlagUsages()) {
		if !strings.Contains(global, "`"+name+"`") {
			t.Errorf("%s doesn't mention %s under Global flags", commandsPage, name)
		}
	}

	for _, c := range root.Commands() {
		heading := "### `" + c.CommandPath() + "`"
		text := section(t, commandsPage, heading)
		defined := definedFlags(c)

		for _, name := range defined {
			if !regexp.MustCompile(regexp.QuoteMeta(name) + `\b`).MatchString(text) {
				t.Errorf("%s doesn't mention %s under %q", commandsPage, name, heading)
			}
		}

		for _, name := range tableFlags(text) {
			if !slices.Contains(defined, name) {
				t.Errorf("%s lists %s under %q, but the command doesn't have it", commandsPage, name, heading)
			}
		}
	}
}

func TestDocs_Dependencies(t *testing.T) {
	// An indirect dependency ends in a comment, so it doesn't match.
	direct := submatches(`(?m)^(?:require |\t)(\S+) v\S+$`, readFile(t, "go.mod"))
	listed := submatches("(?m)^\\| *`([^`]+)`", section(t, dependenciesPage, "## The direct dependencies"))

	assertSameNames(t, dependenciesPage, direct, listed)
}

func TestDocs_PackageStructure(t *testing.T) {
	for page, heading := range map[string]string{
		overviewPage: "## Package structure",
		agentsPage:   "## Package layout",
	} {
		for _, p := range treePaths(section(t, page, heading)) {
			if _, err := os.Stat(p); err != nil {
				t.Errorf("%s lists %s, which doesn't exist", page, p)
			}
		}
	}

	listed := treePaths(section(t, overviewPage, "## Package structure"))

	for _, p := range packages(t) {
		if !slices.Contains(listed, p) {
			t.Errorf("%s doesn't list the package %s", overviewPage, p)
		}
	}
}

// definedFlags returns the flags c and its subcommands define themselves.
func definedFlags(c *cobra.Command) []string {
	names := flagNames(c.NonInheritedFlags().FlagUsages())
	for _, sub := range c.Commands() {
		names = append(names, definedFlags(sub)...)
	}

	return names
}

// flagNames reads the names from the usage text: visiting the flags takes an
// import of pflag, which would make it a direct dependency.
func flagNames(usages string) []string {
	return submatches(`(?m)^ +(?:-\w, )?(--[\w-]+)`, usages)
}

// tableFlags returns the flags in the first column of the tables in text.
func tableFlags(text string) []string {
	var names []string

	for _, cell := range submatches(`(?m)^\| *(`+"`-[^|]*"+`)\|`, text) {
		names = append(names, submatches(`(--[\w-]+)`, cell)...)
	}

	return names
}

// packages returns the directories under internal/ that hold a package of the
// binary: Go files other than tests.
func packages(t *testing.T) []string {
	t.Helper()

	var dirs []string

	err := fs.WalkDir(os.DirFS("."), "internal", func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if dir := path.Dir(p); path.Ext(p) == ".go" && !strings.HasSuffix(p, "_test.go") && !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return dirs
}

// treePaths returns the path of every entry in a tree drawn with ├── and └──,
// where each level is four characters wide.
func treePaths(tree string) []string {
	var parents, paths []string

	for line := range strings.Lines(tree) {
		indent, entry, ok := strings.Cut(line, "── ")
		if !ok {
			continue
		}

		name, _, _ := strings.Cut(strings.TrimSpace(entry), " ")
		depth := min(utf8.RuneCountInString(indent)/4, len(parents))
		parents = append(parents[:depth], name)
		paths = append(paths, path.Join(parents...))
	}

	return paths
}

func assertSameNames(t *testing.T, page string, code, docs []string) {
	t.Helper()

	if len(code) == 0 {
		t.Fatalf("found nothing in the code to compare with %s", page)
	}

	for _, name := range code {
		if !slices.Contains(docs, name) {
			t.Errorf("%s doesn't list %s", page, name)
		}
	}

	for _, name := range docs {
		if !slices.Contains(code, name) {
			t.Errorf("%s lists %s, but the code doesn't have it", page, name)
		}
	}
}

// section returns the text of page from heading up to the next one of the same
// or a higher level.
func section(t *testing.T, page, heading string) string {
	t.Helper()

	_, text, ok := strings.Cut(readFile(t, page), "\n"+heading+"\n")
	if !ok {
		t.Fatalf("%s has no section %q", page, heading)
	}

	level, _, _ := strings.Cut(heading, " ")
	for n := 1; n <= len(level); n++ {
		text, _, _ = strings.Cut(text, "\n"+strings.Repeat("#", n)+" ")
	}

	return text
}

func submatches(pattern, text string) []string {
	var found []string
	for _, match := range regexp.MustCompile(pattern).FindAllStringSubmatch(text, -1) {
		found = append(found, match[1])
	}

	return found
}

func readFile(t *testing.T, name string) string {
	t.Helper()

	content, err := os.ReadFile(filepath.FromSlash(name))
	if err != nil {
		t.Fatal(err)
	}

	return string(content)
}
