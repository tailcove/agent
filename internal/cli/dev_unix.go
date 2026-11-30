//go:build unix

package cli

import (
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"unsafe"
)

// foregroundTerminal is the terminal on stdin when tailcove is in its
// foreground, or -1. The command then gets the terminal's foreground: Ctrl-C
// reaches it and its children straight from the terminal, and it can read the
// keyboard and change the terminal's mode the way it would on its own.
func foregroundTerminal(stdin io.Reader, tty bool) int {
	file, ok := stdin.(*os.File)
	if !ok || !tty {
		return -1
	}

	fd := int(file.Fd())

	var group int32
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(syscall.TIOCGPGRP), uintptr(unsafe.Pointer(&group))); errno != 0 {
		return -1
	}

	// In the background (tailcove dev ... &) the terminal stays with the shell.
	if int(group) != syscall.Getpgrp() {
		return -1
	}

	return fd
}

// setProcessGroup starts the command in a process group of its own, so a
// signal passed on reaches the programs it starts too (npm run dev's server).
func setProcessGroup(child *exec.Cmd, terminal int) {
	if terminal >= 0 {
		child.SysProcAttr = &syscall.SysProcAttr{Foreground: true, Ctty: terminal}

		return
	}

	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// signalGroup passes a signal on to the command's process group.
func signalGroup(child *exec.Cmd, sig os.Signal) {
	number, ok := sig.(syscall.Signal)
	if !ok || child.Process == nil {
		return
	}

	_ = syscall.Kill(-child.Process.Pid, number)
}

// restoreTerminal takes the terminal's foreground back once the command has
// ended. tailcove is in the background until then, so SIGTTOU, which would
// stop it for touching the terminal, is ignored meanwhile.
func restoreTerminal(terminal int) {
	if terminal < 0 {
		return
	}

	signal.Ignore(syscall.SIGTTOU)
	defer signal.Reset(syscall.SIGTTOU)

	group := int32(syscall.Getpgrp())

	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, uintptr(terminal), uintptr(syscall.TIOCSPGRP), uintptr(unsafe.Pointer(&group)))
}

// exitStatus is the command's exit code, or 128 plus the signal that ended it.
func exitStatus(state *os.ProcessState) int {
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}

	return state.ExitCode()
}
