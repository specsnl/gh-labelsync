package cmd_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/specsnl/gh-labelsync/internal/cmd"
	"github.com/specsnl/gh-labelsync/internal/labelsync"
)

// extensionCommand is what the user types when labelsync is a gh extension.
const extensionCommand = "gh labelsync"

var commandNames = []string{labelsync.AppName, extensionCommand}

// typedCommand is a command in a help text: on an indented line of its own, or
// in quotes.
var typedCommand = regexp.MustCompile(`(?m)(?:^  |")((?:gh )?labelsync)(?: |$)`)

// Help and examples name the command the user can type, which depends on how
// labelsync was installed.
func TestCommandName_Help(t *testing.T) {
	for _, name := range commandNames {
		for _, command := range []string{
			"", "cache", "cache info", "cache clear", "export", "groups", "init", "schema", "sync", "version",
		} {
			t.Run(strings.TrimSpace(name+" "+command), func(t *testing.T) {
				_, stdout, _, err := runApp(t, cmd.NewApp(name), nil, append(strings.Fields(command), "--help")...)
				if err != nil {
					t.Fatalf("help: %v", err)
				}

				if usage := "\nUsage:\n  " + strings.TrimSpace(name+" "+command) + " "; !strings.Contains(stdout, usage) {
					t.Errorf("the help has no usage line %q:\n%s", usage, stdout)
				}

				for _, match := range typedCommand.FindAllStringSubmatch(stdout, -1) {
					if match[1] != name {
						t.Errorf("the help names %q, want %q:\n%s", match[1], name, stdout)
					}
				}
			})
		}
	}
}

func TestCommandName_Hints(t *testing.T) {
	for _, name := range commandNames {
		t.Run(name, func(t *testing.T) {
			_, _, stderr, err := runApp(t, cmd.NewApp(name), nil, "init", "--config", filepath.Join(t.TempDir(), "labels.yml"))
			if err != nil {
				t.Fatalf("init: %v", err)
			}

			if want := "then run: " + name + " sync --dry-run"; !strings.Contains(stderr, want) {
				t.Errorf("stderr = %q, want %q", stderr, want)
			}

			_, _, _, err = runApp(t, cmd.NewApp(name), nil, "nope")
			if want := `for "` + name + `"`; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("error = %v, want it to end in %s", err, want)
			}
		})
	}
}

// A file or a version line is read by others, and by scripts, so it does not
// depend on how the writer installed labelsync.
func TestCommandName_ProductsAreTheSame(t *testing.T) {
	var exports, scaffolds, versions []string

	for _, name := range commandNames {
		app, flags := fakeGitHub(t, labelServer(exportedLabels))
		app.CommandName = name

		_, export, _, err := runApp(t, app, nil, append(flags, "export", "specsnl/example")...)
		if err != nil {
			t.Fatalf("export: %v", err)
		}

		path := filepath.Join(t.TempDir(), "labels.yml")
		if _, _, _, err := runApp(t, cmd.NewApp(name), nil, "init", "--config", path); err != nil {
			t.Fatalf("init: %v", err)
		}

		scaffold, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		_, version, _, err := runApp(t, cmd.NewApp(name), nil, "version")
		if err != nil {
			t.Fatalf("version: %v", err)
		}

		exports = append(exports, export)
		scaffolds = append(scaffolds, string(scaffold))
		versions = append(versions, version)
	}

	for product, got := range map[string][]string{"export": exports, "init": scaffolds, "version": versions} {
		if got[0] != got[1] {
			t.Errorf("%s depends on the command name:\n%s\n---\n%s", product, got[0], got[1])
		}

		if strings.Contains(got[1], extensionCommand) {
			t.Errorf("%s names %q:\n%s", product, extensionCommand, got[1])
		}
	}
}

// gh completes the name of an extension and nothing after it.
func TestCommandName_CompletionIsOnlyOfferedStandalone(t *testing.T) {
	for _, name := range commandNames {
		_, stdout, _, err := runApp(t, cmd.NewApp(name), nil, "--help")
		if err != nil {
			t.Fatalf("help: %v", err)
		}

		if got, want := strings.Contains(stdout, "\n  completion "), name == labelsync.AppName; got != want {
			t.Errorf("as %q the help lists completion: %t, want %t", name, got, want)
		}
	}
}
