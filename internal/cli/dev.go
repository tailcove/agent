package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// devSource is the answer to POST /sources/dev: the person's own source for
// this machine and project, made or reused.
type devSource struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	IngestToken string `json:"ingest_token"`
	IngestURL   string `json:"ingest_url"`
	TailURL     string `json:"tail_url"`
	ExpiresAt   string `json:"expires_at"`
}

// exitNotFound is what a shell answers when the command can't be run.
const exitNotFound = 127

func (a *App) dev(ctx context.Context, g globals, args []string) error {
	flags, command, separated := splitCommand(args)

	fs := newFlags("dev", &g)
	projectFlag := fs.String("project", "", "")
	levelFlag := fs.String("level", "", "")
	noOpen := fs.Bool("no-open", false, "")

	if _, done, err := a.parse(fs, &g, flags, 0); done || err != nil {
		return err
	}

	switch {
	case !separated:
		return usageError("dev", "put the command to run after --, as in: tailcove dev -- npm run dev")
	case len(command) == 0:
		return usageError("dev", "there's no command after --")
	}

	level, err := parseLevel("dev", *levelFlag)
	if err != nil {
		return err
	}

	masker, err := a.secretMasker("dev")
	if err != nil {
		return err
	}

	project := firstNonEmpty(*projectFlag, filepath.Base(a.Dir))

	source, err := a.devSource(ctx, g, project)

	var p *piper

	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case isRefusal(err) || isUsage(err):
		return err
	case err != nil:
		a.notice("tailcove dev: logs won't be sent to Tailcove (%v); running the command anyway", err)
	default:
		endpoint, endpointErr := normalizeIngest(source.IngestURL)
		if endpointErr != nil || source.IngestToken == "" {
			a.notice("tailcove dev: logs won't be sent to Tailcove (the answer has no ingest address and token tailcove can use); running the command anyway")

			break
		}

		a.announce(source, *noOpen)

		p = a.newPiper("tailcove dev", endpoint, source.IngestToken, a.hostname(), level, masker)
	}

	if a.IgnoreSIGPIPE != nil {
		a.IgnoreSIGPIPE()
	}

	// Ctrl-C while the source was being set up: don't start the command.
	if ctx.Err() != nil {
		return ctx.Err()
	}

	finish := func() {}
	if p != nil {
		finish = p.startSending()
	}

	code, err := a.runChild(command, p)

	finish()

	if err != nil {
		return err
	}

	if code == exitOK {
		return nil
	}

	return &exitError{code: code, final: true}
}

// splitCommand splits dev's arguments at the first --: tailcove's flags
// before it, the command after it.
func splitCommand(args []string) (flags, command []string, separated bool) {
	for i, arg := range args {
		if arg == "--" {
			return args[:i], args[i+1:], true
		}
	}

	return args, nil, false
}

// devSource asks the API for this machine's dev source of the project.
func (a *App) devSource(ctx context.Context, g globals, project string) (devSource, error) {
	s, err := a.session(g)
	if err != nil {
		return devSource{}, err
	}

	c, err := s.client(a)
	if err != nil {
		return devSource{}, err
	}

	if err := c.mayWrite("sources:write"); err != nil {
		return devSource{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, a.timing.devRegister)
	defer cancel()

	var answer data[devSource]

	body := mustJSON(map[string]string{"device_name": a.hostname(), "project": project})
	header := http.Header{"Idempotency-Key": {idempotencyKey()}}

	// One attempt, without call's retries: when Tailcove is away the command
	// runs at once, without its logs, rather than after a wait.
	if err := c.do(ctx, http.MethodPost, "/sources/dev", nil, body, "application/json", header, &answer); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return devSource{}, fmt.Errorf("%s didn't answer within %s", webBase(s.api), a.timing.devRegister)
		}

		return devSource{}, c.explain(err, "sources:write")
	}

	return answer.Data, nil
}

// isRefusal is the API saying no to the dev source itself (a 422, such as
// the limit of dev sources a person may have): dev stops there.
func isRefusal(err error) bool {
	var refused *apiError

	return errors.As(err, &refused) && (refused.status == http.StatusUnprocessableEntity || refused.status == http.StatusBadRequest)
}

func isUsage(err error) bool {
	var exit *exitError

	return errors.As(err, &exit) && exit.code == exitUsage
}

// announce says where the logs go and opens live tail in the browser, the way
// login opens its page: not with --no-open, and quietly not when there's no
// browser to open.
func (a *App) announce(source devSource, noOpen bool) {
	name := firstNonEmpty(source.Name, source.ID)

	if expires, err := time.Parse(time.RFC3339, source.ExpiresAt); err == nil {
		a.notice("Logs go to %s (deleted %s after the last run): %s", name, roughDuration(expires.Sub(a.Now())), source.TailURL)
	} else {
		a.notice("Logs go to %s: %s", name, source.TailURL)
	}

	if !noOpen && a.OpenURL != nil && isWebPage(source.TailURL) {
		_ = a.OpenURL(source.TailURL)
	}
}

// roughDuration says a duration the way a person would: 30 minutes, 24 hours,
// 7 days.
func roughDuration(d time.Duration) string {
	switch {
	case d < 90*time.Second:
		return "a minute"
	case d < 90*time.Minute:
		return plural(int(d.Round(time.Minute)/time.Minute), "minute")
	case d < 36*time.Hour:
		return plural(int(d.Round(time.Hour)/time.Hour), "hour")
	}

	return plural(int(d.Round(24*time.Hour)/(24*time.Hour)), "day")
}

// runChild runs the command with stdin attached and its output passed
// through, each line also queued on p when there is one. It returns the
// command's exit code, or 128 plus the signal that ended it, as a shell does.
func (a *App) runChild(command []string, p *piper) (int, error) {
	child := exec.Command(command[0], command[1:]...)
	child.Dir = a.Dir
	child.Stdin = a.Stdin
	child.WaitDelay = a.timing.devDrain

	stdout := &relay{app: a, out: a.Stdout, piper: p, stream: "stdout"}
	stderr := &relay{app: a, out: a.Stderr, piper: p, stream: "stderr"}
	child.Stdout, child.Stderr = stdout, stderr

	terminal := foregroundTerminal(a.Stdin, a.StdinTTY)
	setProcessGroup(child, terminal)

	if err := child.Start(); err != nil {
		return 0, &exitError{code: exitNotFound, message: fmt.Sprintf("can't run %s: %v", command[0], plainExecError(err))}
	}

	a.setForward(func(sig os.Signal) { signalGroup(child, sig) })

	err := child.Wait()

	a.setForward(nil)
	restoreTerminal(terminal)

	stdout.finish()
	stderr.finish()

	if child.ProcessState == nil {
		return 0, failure("running %s: %v", command[0], err)
	}

	return exitStatus(child.ProcessState), nil
}

// plainExecError drops the "exec: " Go puts in front of a command that
// isn't found.
func plainExecError(err error) error {
	var notFound *exec.Error
	if errors.As(err, &notFound) {
		return notFound.Err
	}

	return err
}

// relay is where a command's stdout or stderr goes: each chunk is written on
// at once, so the person sees prompts and partial lines as they come, and
// every whole line is queued to be sent.
type relay struct {
	app    *App
	out    io.Writer
	piper  *piper // nil when the lines aren't sent
	stream string

	broken    bool
	line      []byte
	truncated bool
}

func (r *relay) Write(chunk []byte) (int, error) {
	n := len(chunk)

	if !r.broken {
		if _, err := r.out.Write(chunk); err != nil {
			r.broken = true
			r.app.notice("tailcove dev: can't write to %s any more (%v); the command keeps running", r.stream, err)
		}
	}

	// The command's output never fails because of tailcove.
	if r.piper == nil {
		return n, nil
	}

	for len(chunk) > 0 {
		end := len(chunk)
		newline := false

		for i, c := range chunk {
			if c == '\n' {
				end, newline = i+1, true

				break
			}
		}

		if room := pipeMaxLine - len(r.line); room >= end {
			r.line = append(r.line, chunk[:end]...)
		} else {
			r.line = append(r.line, chunk[:max(room, 0)]...)
			r.truncated = true
		}

		if newline {
			r.piper.enqueue(r.line, r.truncated, r.stream)
			r.line, r.truncated = r.line[:0], false
		}

		chunk = chunk[end:]
	}

	return n, nil
}

// finish queues the last line when the output didn't end with a newline.
func (r *relay) finish() {
	if r.piper != nil && len(r.line) > 0 {
		r.piper.enqueue(r.line, r.truncated, r.stream)
		r.line, r.truncated = nil, false
	}
}
