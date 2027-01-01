//go:build !windows

package adb

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func configureMirrorSupervisor(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// The supervisor is the group leader. Its PID stays reserved until the
// parent reaps it, even if scrcpy exits before its helpers.
func prepareMirrorGroup() error {
	if sid, err := unix.Getsid(0); err != nil || sid != os.Getpid() || os.Getpid() <= 1 {
		return fmt.Errorf("mirror supervisor requires a private process group")
	}
	signal.Ignore(syscall.SIGPIPE)
	return nil
}

func terminateMirror(cmd *exec.Cmd, exited <-chan error) {
	// The supervisor catches SIGTERM. Its children inherit the group.
	_ = syscall.Kill(-os.Getpid(), syscall.SIGTERM)
	select {
	case <-exited:
	case <-time.After(time.Second):
		_ = cmd.Process.Kill()
		<-exited
	}
}

// Called only while the supervisor is alive or still unreaped. This also
// covers an unexpected death before the handshake.
func killMirrorGroup(supervisor *os.Process) {
	_ = syscall.Kill(-supervisor.Pid, syscall.SIGKILL)
}

func finishMirrorGroup() { _ = syscall.Kill(-os.Getpid(), syscall.SIGKILL) }
