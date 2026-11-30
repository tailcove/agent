// Package cli is the tailcove command line tool. A command reaches the world
// only through the App's fields (the standard streams, the environment, the
// clock, the HTTP client, the commands it runs), so the tests drive every
// command against fakes.
package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Exit codes: 0 ok, 1 failure (or a deploy the check says regressed), 2 a
// command or flag tailcove can't use. A command stopped with Ctrl-C ends with
// 130, as shells expect, except tail and pipe, for which stopping is the
// normal way to end.
const (
	exitOK          = 0
	exitFailure     = 1
	exitUsage       = 2
	exitInterrupted = 130
)

// App holds everything a command touches outside its own code.
type App struct {
	Version string

	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	// StdinTTY and StdoutTTY say whether the streams are terminals: init only
	// asks questions on one, and color is only for one.
	StdinTTY  bool
	StdoutTTY bool

	Getenv   func(string) string
	Now      func() time.Time
	Sleep    func(ctx context.Context, d time.Duration) error
	HTTP     *http.Client
	Hostname func() (string, error)
	HomeDir  func() (string, error)

	// Dir is the directory init and deploy look at: the working directory.
	Dir  string
	GOOS string

	// OpenURL opens a page in the browser. Exec runs a program with the
	// standard streams attached (init's install step). Git runs git in a
	// directory and returns what it printed.
	OpenURL func(url string) error
	Exec    func(ctx context.Context, dir, name string, args ...string) error
	Git     func(ctx context.Context, dir string, args ...string) (string, error)

	// IgnoreSIGPIPE is set by main, so that pipe outlives a closed stdout.
	IgnoreSIGPIPE func()

	timing timing

	// forward, while dev runs a command, takes the signals main hands over
	// through Signal.
	forwardMu sync.Mutex
	forward   func(os.Signal)
	input     *bufio.Reader // Stdin, read a line at a time by init's questions
}

// timing holds the waits the commands use; the tests shorten them.
type timing struct {
	tailInterval   time.Duration // between two polls of tail (the API allows 60 requests a minute per token)
	pipeFlushAge   time.Duration // the oldest line a pipe batch holds before it is sent
	pipeGrace      time.Duration // how long pipe keeps reading after Ctrl-C
	pipeFinalFlush time.Duration // how long pipe tries to send what is left when it ends
	pipeBackoff    time.Duration // the first wait between two attempts of a pipe batch
	pipeRequest    time.Duration // how long one pipe request may take
	devRegister    time.Duration // how long dev waits for its source before running the command anyway
	devDrain       time.Duration // how long dev reads a command's output after it ends (a child it left behind may hold it open)
	deployPoll     time.Duration // between two looks at a deploy check
	retryBase      time.Duration // the first wait before an API request is tried again
	uploadBackoff  time.Duration // the first wait before a source map upload is tried again
}

func defaultTiming() timing {
	return timing{
		tailInterval:   2 * time.Second,
		pipeFlushAge:   time.Second,
		pipeGrace:      3 * time.Second,
		pipeFinalFlush: 5 * time.Second,
		pipeBackoff:    time.Second,
		pipeRequest:    10 * time.Second,
		devRegister:    15 * time.Second,
		devDrain:       2 * time.Second,
		deployPoll:     10 * time.Second,
		retryBase:      time.Second,
		uploadBackoff:  2 * time.Second,
	}
}

// New returns an App wired to the real process: its streams, environment,
// clock and network.
func New(version string) *App {
	dir, err := os.Getwd()
	if err != nil {
		dir = "."
	}

	app := &App{
		Version:   version,
		Stdin:     os.Stdin,
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
		StdinTTY:  isTerminal(os.Stdin),
		StdoutTTY: isTerminal(os.Stdout),
		Getenv:    os.Getenv,
		Now:       time.Now,
		Sleep:     sleepContext,
		HTTP:      newHTTPClient(),
		Hostname:  os.Hostname,
		HomeDir:   os.UserHomeDir,
		Dir:       dir,
		GOOS:      runtime.GOOS,
		Exec:      runCommand,
		Git:       runGit,
		timing:    defaultTiming(),
	}

	app.OpenURL = func(url string) error { return openBrowser(app.GOOS, app.Getenv, url) }

	return app
}

// Main runs the command line args and returns the exit code. It never lets a
// Go panic reach the terminal as a stack trace.
func (a *App) Main(ctx context.Context, args []string) (code int) {
	defer func() {
		if recovered := recover(); recovered != nil {
			fmt.Fprintf(a.Stderr, "tailcove: something went wrong inside tailcove (%v); please report it at https://github.com/tailcove/agent/issues\n", recovered)

			code = exitFailure
		}
	}()

	return a.exitCode(ctx, a.run(ctx, args))
}

func (a *App) exitCode(ctx context.Context, err error) int {
	if err == nil {
		return exitOK
	}

	var exit *exitError

	// The exit code of the command dev ran is passed on as it is, Ctrl-C or not.
	if errors.As(err, &exit) && exit.final {
		return exit.code
	}

	// Whatever went wrong after Ctrl-C is the stop the person asked for.
	if ctx.Err() != nil {
		return exitInterrupted
	}

	if errors.As(err, &exit) {
		if exit.message != "" {
			fmt.Fprintf(a.Stderr, "tailcove: %s\n", exit.message)
		}

		if exit.code == exitUsage && exit.message != "" {
			if exit.command != "" {
				fmt.Fprintf(a.Stderr, "Run 'tailcove help %s' for its flags.\n", exit.command)
			} else {
				fmt.Fprintln(a.Stderr, "Run 'tailcove help' for the commands.")
			}
		}

		return exit.code
	}

	fmt.Fprintf(a.Stderr, "tailcove: %v\n", err)

	return exitFailure
}

// globals are the flags every command takes.
type globals struct {
	api   string
	token string
	help  bool
}

func (a *App) run(ctx context.Context, args []string) error {
	var g globals

	for len(args) > 0 {
		arg := args[0]
		if arg == "--" || arg == "-" || !strings.HasPrefix(arg, "-") {
			break
		}

		name, value, hasValue := splitFlag(arg)

		switch name {
		case "h", "help":
			fmt.Fprint(a.Stdout, mainHelp)

			return nil
		case "v", "version":
			return a.version(ctx, g, nil)
		case "api", "token":
			if !hasValue {
				if len(args) < 2 {
					return usageError("", "%s needs a value", arg)
				}

				value = args[1]
				args = args[1:]
			}

			if name == "api" {
				g.api = value
			} else {
				g.token = value
			}
		default:
			return usageError("", "unknown flag %s", arg)
		}

		args = args[1:]
	}

	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}

	if len(args) == 0 {
		fmt.Fprint(a.Stderr, mainHelp)

		return &exitError{code: exitUsage}
	}

	command, rest := args[0], args[1:]

	switch command {
	case "login":
		return a.login(ctx, g, rest)
	case "logout":
		return a.logout(ctx, g, rest)
	case "whoami":
		return a.whoami(ctx, g, rest)
	case "sources":
		return a.sources(ctx, g, rest)
	case "tail":
		return a.tail(ctx, g, rest)
	case "search":
		return a.search(ctx, g, rest)
	case "pipe":
		return a.pipe(ctx, g, rest)
	case "dev":
		return a.dev(ctx, g, rest)
	case "init":
		return a.initProject(ctx, g, rest)
	case "deploy":
		return a.deploy(ctx, g, rest)
	case "sourcemaps":
		return a.sourcemaps(ctx, g, rest)
	case "version":
		return a.version(ctx, g, rest)
	case "help":
		return a.help(rest)
	}

	return usageError("", "unknown command %q", command)
}

func (a *App) version(_ context.Context, g globals, args []string) error {
	fs := newFlags("version", &g)

	if _, done, err := a.parse(fs, &g, args, 0); done || err != nil {
		return err
	}

	fmt.Fprintf(a.Stdout, "tailcove %s (%s/%s)\n", a.Version, a.GOOS, runtime.GOARCH)

	return nil
}

func (a *App) help(args []string) error {
	if len(args) == 0 {
		fmt.Fprint(a.Stdout, mainHelp)

		return nil
	}

	text, ok := commandHelp[args[0]]
	if !ok {
		return usageError("", "there is no command %q", args[0])
	}

	fmt.Fprint(a.Stdout, text)

	return nil
}

// Signal is how main hands over a SIGINT or SIGTERM. While dev runs a
// command the signal is passed on to it and Signal returns true; otherwise it
// returns false and main stops the command as usual.
func (a *App) Signal(sig os.Signal) bool {
	a.forwardMu.Lock()
	forward := a.forward
	a.forwardMu.Unlock()

	if forward == nil {
		return false
	}

	forward(sig)

	return true
}

func (a *App) setForward(forward func(os.Signal)) {
	a.forwardMu.Lock()
	defer a.forwardMu.Unlock()

	a.forward = forward
}

// notice writes one line for the person at the terminal to stderr, so it
// never mixes with the output another program reads.
func (a *App) notice(format string, args ...any) {
	fmt.Fprintf(a.Stderr, format+"\n", args...)
}

// exitError ends the program with a code and a message (none when the command
// already said why).
type exitError struct {
	code    int
	message string
	command string // a usage error points at this command's help
	final   bool   // the exit code of a command dev ran, kept even after Ctrl-C
}

func (e *exitError) Error() string {
	return e.message
}

// usageError is a command or flag tailcove can't use: exit code 2.
func usageError(command, format string, args ...any) error {
	return &exitError{code: exitUsage, message: fmt.Sprintf(format, args...), command: command}
}

// failure is anything else that went wrong: exit code 1.
func failure(format string, args ...any) error {
	return &exitError{code: exitFailure, message: fmt.Sprintf(format, args...)}
}

// quietFailure is exit code 1 when the command has already printed why.
func quietFailure() error {
	return &exitError{code: exitFailure}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}

	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// isTerminal says whether f is a terminal rather than a file or a pipe.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()

	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func (a *App) hostname() string {
	if a.Hostname != nil {
		if name, err := a.Hostname(); err == nil && name != "" {
			return name
		}
	}

	return "tailcove-cli"
}
