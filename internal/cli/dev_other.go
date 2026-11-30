//go:build !unix

package cli

import (
	"io"
	"os"
	"os/exec"
)

// foregroundTerminal: the command shares tailcove's console, which already
// gives it Ctrl-C and the keyboard.
func foregroundTerminal(io.Reader, bool) int {
	return -1
}

func setProcessGroup(*exec.Cmd, int) {}

// signalGroup: Ctrl-C reaches the command from the console itself; any other
// stop ends it.
func signalGroup(child *exec.Cmd, sig os.Signal) {
	if sig == os.Interrupt || child.Process == nil {
		return
	}

	_ = child.Process.Kill()
}

func restoreTerminal(int) {}

func exitStatus(state *os.ProcessState) int {
	return state.ExitCode()
}
