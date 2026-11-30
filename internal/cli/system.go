package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strings"
)

// openBrowser opens an http or https page with the system's own opener and
// does not wait for it. On Linux it only tries when there is a display: on a
// server, xdg-open would start a text browser in the middle of the terminal.
func openBrowser(goos string, getenv func(string) string, page string) error {
	u, err := url.Parse(page)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("not a web page: %q", page)
	}

	var command *exec.Cmd

	switch goos {
	case "darwin":
		command = exec.Command("open", page)
	case "windows":
		command = exec.Command("rundll32", "url.dll,FileProtocolHandler", page)
	default:
		if getenv("DISPLAY") == "" && getenv("WAYLAND_DISPLAY") == "" {
			return errors.New("no display to open a browser on")
		}

		command = exec.Command("xdg-open", page)
	}

	if err := command.Start(); err != nil {
		return err
	}

	go func() { _ = command.Wait() }()

	return nil
}

// runCommand runs a program in dir with the terminal's streams, for init's
// install step: the person sees npm or composer as if they had typed it.
func runCommand(ctx context.Context, dir, name string, args ...string) error {
	command := exec.CommandContext(ctx, name, args...)
	command.Dir = dir
	command.Stdin = os.Stdin
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr

	return command.Run()
}

// runGit runs git in dir and returns what it printed, trimmed.
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	command := exec.CommandContext(ctx, "git", args...)
	command.Dir = dir

	var output bytes.Buffer

	command.Stdout = &output

	if err := command.Run(); err != nil {
		return "", err
	}

	return strings.TrimSpace(output.String()), nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))

	for key := range m {
		keys = append(keys, key)
	}

	sort.Strings(keys)

	return keys
}
