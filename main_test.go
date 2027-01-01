package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/specsnl/gh-labelsync/internal/cmd"
	"github.com/specsnl/gh-labelsync/internal/github"
	"github.com/specsnl/gh-labelsync/internal/labelsync"
	"github.com/specsnl/gh-labelsync/internal/util/exit"
	"github.com/specsnl/gh-labelsync/internal/util/output"
)

// hangEnv makes the test binary run a command that ignores its context, for
// TestRun_SecondInterruptKills.
const hangEnv = "LABELSYNC_TEST_HANG"

func TestMain(m *testing.M) {
	if os.Getenv(hangEnv) != "" {
		os.Exit(int(runTree(os.Stdout, os.Stderr, func(context.Context) error {
			fmt.Println("ready")
			time.Sleep(time.Minute)

			return nil
		}, "wait")))
	}

	os.Exit(m.Run())
}

// runTree is run over the real command tree, with a `wait` command added that
// calls wait.
func runTree(stdout, stderr io.Writer, wait func(context.Context) error, args ...string) exit.Code {
	return runApp(cmd.NewApp(labelsync.AppName), stdout, stderr, wait, args...)
}

func runApp(app *cmd.App, stdout, stderr io.Writer, wait func(context.Context) error, args ...string) exit.Code {
	root := cmd.NewRootCmd(app)
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetArgs(args)
	root.AddCommand(&cobra.Command{Use: "wait", RunE: func(c *cobra.Command, _ []string) error {
		return wait(c.Context())
	}})

	return run(app, root.ExecuteContext)
}

func TestCommandName(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		want string
	}{
		{"the gh extension", "/home/me/.local/share/gh/extensions/gh-labelsync/gh-labelsync", "gh labelsync"},
		{"Homebrew", "/opt/homebrew/bin/labelsync", "labelsync"},
		{"a downloaded release file", "labelsync-linux-amd64", "labelsync"},
		{"only the directory has the prefix", "/src/gh-labelsync/labelsync", "labelsync"},
		{"an unknown path", "", "labelsync"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := commandName(tc.path); got != tc.want {
				t.Errorf("commandName(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

func TestRun_WithoutASignal(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code exit.Code
		want string
	}{
		{"success", nil, exit.OK, ""},
		{"a failure is printed once", errors.New("it broke"), exit.Error, `{"level":"error","message":"it broke"}` + "\n"},
		{"an outcome is silent", &exit.Err{Code: exit.Drift}, exit.Drift, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			code := runTree(&stdout, &stderr, func(context.Context) error { return tc.err }, "wait", "--output=json")

			if code != tc.code || stderr.String() != tc.want {
				t.Errorf("run = %s with stderr %q, want %s with %q", code, stderr.String(), tc.code, tc.want)
			}
		})
	}
}

// The signal cancels the context, says so once, and decides the exit code. The
// cancellation the command returns is not printed as a failure on top of it.
func TestRun_Signal(t *testing.T) {
	for _, tc := range []struct {
		sig  syscall.Signal
		code exit.Code
		want string
	}{
		{syscall.SIGINT, exit.Interrupted, "interrupted, stopping (press Ctrl-C again to force)"},
		{syscall.SIGTERM, exit.Terminated, "terminated, stopping"},
	} {
		t.Run(tc.sig.String(), func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			// Sent from inside the command, once run diverts it: before that it
			// would kill the test binary.
			code := runTree(&stdout, &stderr, func(ctx context.Context) error {
				kill(t, tc.sig)
				<-ctx.Done()

				return ctx.Err()
			}, "wait", "--output=json")

			if want := fmt.Sprintf(`{"level":"warn","message":%q}`+"\n", tc.want); code != tc.code || stderr.String() != want {
				t.Errorf("run = %s with stderr %q, want %s with %q", code, stderr.String(), tc.code, want)
			}
		})
	}
}

// Ctrl-C in the middle of an apply is when a user most needs to know what was
// already changed, so the applied record still goes out.
func TestRun_InterruptedApplyReportsWhatItChanged(t *testing.T) {
	const labels = "/repos/specsnl/example/labels"

	creates := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rate_limit":
			_, _ = fmt.Fprint(w, `{"resources":{"core":{"limit":5000,"remaining":5000,"reset":4102444800}}}`)
		case r.URL.Path == labels && r.Method == http.MethodGet:
			_, _ = fmt.Fprint(w, `[]`)
		case r.URL.Path == labels && r.Method == http.MethodPost:
			creates++

			if creates == 2 {
				_, _ = io.Copy(io.Discard, r.Body)

				kill(t, syscall.SIGINT)
				<-r.Context().Done()

				return
			}

			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprint(w, `{}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)

	config := filepath.Join(t.TempDir(), "labels.yml")
	if err := os.WriteFile(config, []byte(`version: 1
groups:
  ours:
    repos: [specsnl/example]
defaults:
  groups: [ours]
labels:
  - {name: one, color: "d73a4a"}
  - {name: two, color: "0e8a16"}
  - {name: three, color: "1d76db"}
`), 0o600); err != nil {
		t.Fatalf("writing the config: %v", err)
	}

	app := cmd.NewApp(labelsync.AppName)
	app.GitHub = []github.Option{github.WithBaseURL(server.URL), github.WithCacheDir(t.TempDir())}

	var stdout, stderr bytes.Buffer

	code := runApp(app, &stdout, &stderr, nil,
		"sync", "--config", config, "--token", "gho_test", "--output=json", "--write-rate=6000")

	if code != exit.Interrupted {
		t.Errorf("exit code = %s, want %s; stderr: %s", code, exit.Interrupted, stderr.String())
	}

	if want := `"kind":"applied","repositories":1,"created":1,`; !strings.Contains(stdout.String(), want) {
		t.Errorf("stdout = %q, want the applied record with %q", stdout.String(), want)
	}

	if strings.Contains(stderr.String(), `"level":"error"`) {
		t.Errorf("stderr = %q, want no failure next to the interruption", stderr.String())
	}
}

func TestRun_SecondInterruptKills(t *testing.T) {
	stdout, stdoutW := pipe(t)
	stderr, stderrW := pipe(t)

	p, err := os.StartProcess(os.Args[0], []string{os.Args[0], "-test.run=^$"}, &os.ProcAttr{
		Env:   append(os.Environ(), hangEnv+"=1"),
		Files: []*os.File{nil, stdoutW, stderrW},
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	t.Cleanup(func() { _ = p.Kill() })

	_ = stdoutW.Close()
	_ = stderrW.Close()

	readUntil(t, stdout, "ready")
	send(t, p, os.Interrupt)
	// The notice comes after the default handling is back.
	readUntil(t, stderr, "press Ctrl-C again to force")
	send(t, p, os.Interrupt)

	state, err := p.Wait()
	if err != nil {
		t.Fatalf("wait: %v", err)
	}

	if ws, ok := state.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGINT {
		t.Errorf("process ended with %s, want killed by SIGINT", state)
	}
}

func kill(t *testing.T, sig syscall.Signal) {
	t.Helper()

	if err := syscall.Kill(os.Getpid(), sig); err != nil {
		t.Errorf("kill: %v", err)
	}
}

// pipe returns a pipe whose reads give up after 10 seconds, so a process that
// never writes fails the test rather than hanging it.
func pipe(t *testing.T) (r, w *os.File) {
	t.Helper()

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}

	t.Cleanup(func() { _ = r.Close() })

	if err := r.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("deadline: %v", err)
	}

	return r, w
}

func readUntil(t *testing.T, r *os.File, want string) {
	t.Helper()

	lines := bufio.NewScanner(r)
	for lines.Scan() {
		if strings.Contains(lines.Text(), want) {
			return
		}
	}

	t.Fatalf("no line with %q: %v", want, lines.Err())
}

func send(t *testing.T, p *os.Process, sig os.Signal) {
	t.Helper()

	if err := p.Signal(sig); err != nil {
		t.Fatalf("signal %s: %v", sig, err)
	}
}

// What main does with the error it gets back: print it once through the writer,
// or print nothing at all when the non-zero code is an outcome.
func TestReport(t *testing.T) {
	inaccessible := fmt.Errorf("%w: specsnl/old-thing", labelsync.ErrRepoInaccessible)

	for _, tc := range []struct {
		name     string
		err      error
		wantKind string // "" means nothing may be written
		wantCode exit.Code
	}{
		{
			name:     "success prints nothing",
			err:      nil,
			wantCode: exit.OK,
		},
		{
			name:     "a failure is printed with its kind",
			err:      inaccessible,
			wantKind: "repo_inaccessible",
			wantCode: exit.Error,
		},
		{
			name:     "a carried failure keeps its kind",
			err:      &exit.Err{Code: exit.Skipped, Err: inaccessible},
			wantKind: "repo_inaccessible",
			wantCode: exit.Skipped,
		},
		{
			name:     "a silent carrier prints nothing",
			err:      &exit.Err{Code: exit.Drift},
			wantCode: exit.Drift,
		},
		{
			name:     "drift and skipped combine",
			err:      &exit.Err{Code: exit.Drift | exit.Skipped},
			wantCode: 6,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			report(output.NewJSONWriter(&stdout, &stderr), tc.err)

			if stdout.Len() != 0 {
				t.Errorf("a failure reached stdout: %q", stdout.String())
			}

			switch tc.wantKind {
			case "":
				if stderr.Len() != 0 {
					t.Errorf("want nothing printed, got: %q", stderr.String())
				}
			default:
				if !strings.Contains(stderr.String(), `"error_kind":"`+tc.wantKind+`"`) {
					t.Errorf("stderr = %q, want error_kind %q", stderr.String(), tc.wantKind)
				}
			}

			if code := exit.Of(tc.err); code != tc.wantCode {
				t.Errorf("exit code = %s, want %s", code, tc.wantCode)
			}
		})
	}
}

// The silent path is about the Err field, not the code: a carrier holding a real
// failure has to print even though it also carries an outcome-shaped code.
func TestReport_SilenceFollowsTheErrFieldNotTheCode(t *testing.T) {
	var stdout, stderr bytes.Buffer

	report(output.NewPrettyWriter(&stdout, &stderr, []string{}), &exit.Err{
		Code: exit.Skipped,
		Err:  errors.New("it broke"),
	})

	if !strings.Contains(stderr.String(), "it broke") {
		t.Errorf("stderr = %q, want the wrapped failure", stderr.String())
	}
}
