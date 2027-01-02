// Command labelsync synchronises GitHub issue/PR labels across a configured set
// of repositories, using a local YAML file as the source of truth.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/specsnl/gh-labelsync/internal/cmd"
	"github.com/specsnl/gh-labelsync/internal/labelsync"
	"github.com/specsnl/gh-labelsync/internal/util/exit"
	"github.com/specsnl/gh-labelsync/internal/util/output"
)

// main is the only place in labelsync that calls os.Exit. It skips deferred
// cleanup, so called from inside a command it would leak temp files, unreleased
// locks, and unflushed writers. Commands return an error; the code is derived
// from it here.
func main() {
	// Without a path the name falls back to the standalone command.
	executable, _ := os.Executable()

	app := cmd.NewApp(commandName(executable))

	os.Exit(int(run(app, func(ctx context.Context) error {
		return cmd.ExecuteContext(ctx, app)
	})))
}

// commandName is what the user types to run the file at path. gh saves an
// extension's binary under its repository name, which must start with "gh-".
func commandName(path string) string {
	if strings.HasPrefix(filepath.Base(path), "gh-") {
		return "gh " + labelsync.AppName
	}

	return labelsync.AppName
}

// run calls execute with a context that the first Ctrl-C or SIGTERM cancels, so
// an apply stops at the write it is on and still reports what it changed. A
// second signal gets the default handling, which kills a run that does not stop.
//
// After a signal the exit code is the signal's, and the error execute returns
// only goes to the debug log: it is the cancellation the user asked for.
func run(app *cmd.App, execute func(context.Context) error) exit.Code {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)

	defer signal.Stop(signals)

	ctx, cancel := context.WithCancelCause(context.Background())
	watched := make(chan struct{})

	go func() {
		defer close(watched)

		select {
		case sig := <-signals:
			// Before the notice, so a second Ctrl-C after it always kills.
			signal.Stop(signals)
			app.Stopping(sig)
			cancel(stopped{sig})
		case <-ctx.Done():
		}
	}()

	err := execute(ctx)

	// Waiting for the watcher settles the race with a late signal: the cause is
	// either set by now or never will be.
	cancel(nil)
	<-watched

	if s, ok := errors.AsType[stopped](context.Cause(ctx)); ok {
		slog.Debug("stopped by a signal", "signal", s.sig.String(), "error", err)

		return s.code()
	}

	report(app.Out, err)

	return exit.Of(err)
}

// stopped is the cause of a context that a signal cancelled.
type stopped struct{ sig os.Signal }

func (s stopped) Error() string { return s.sig.String() + " signal received" }

func (s stopped) code() exit.Code {
	if s.sig == syscall.SIGTERM {
		return exit.Terminated
	}

	return exit.Interrupted
}

// report prints err, unless there is nothing to print.
//
// A carrier with a nil Err field is silent: exit code 2 on a drifting dry run
// reports an outcome rather than a failure, and the diff already went to stdout.
// An error line under it would be claiming the run broke.
//
// Printing goes through the Writer, never fmt.Fprintln(os.Stderr, err), because
// the Writer is what puts error_kind on the final line of a JSON run.
//
// It is a function of its own so that a test can drive it.
func report(w output.Writer, err error) {
	if err == nil {
		return
	}

	var carrier *exit.Err
	if errors.As(err, &carrier) && carrier.Err == nil {
		return
	}

	w.WriteErr(err)
}
