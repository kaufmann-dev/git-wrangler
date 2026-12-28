//go:build !windows

package run

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// configureCommandCancellation gives the child its own session, so the whole
// process tree can be killed. Without a controlling terminal, SSH also fails at
// once when it needs a passphrase. In a mere background process group, it would
// be stopped by SIGTTIN or SIGTTOU and hang until the timeout.
func configureCommandCancellation(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.WaitDelay = commandWaitDelay
	cmd.Cancel = func() error {
		return cancelCommand(cmd)
	}
}

// configureInteractiveCommand configures a child that must own the controlling
// terminal, such as an editor. It deliberately sets neither Setsid nor Setpgid:
// keeping the child in git-wrangler's foreground process group lets it read and
// write the terminal, whereas a background process group would raise
// SIGTTIN/SIGTTOU and stop the editor before it could open.
func configureInteractiveCommand(cmd *exec.Cmd) {
	cmd.WaitDelay = commandWaitDelay
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		err := cmd.Process.Kill()
		if errors.Is(err, os.ErrProcessDone) {
			return nil
		}
		return err
	}
}

func cancelCommand(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err == nil {
		if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return nil
	}
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	err = cmd.Process.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}
