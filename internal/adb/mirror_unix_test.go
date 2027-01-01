//go:build !windows

package adb

import (
	"context"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A mirror that ignores the request to end is killed with the rest of its
// process group.
func TestStopMirrorGroupKillsAStubbornMirror(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	command := exec.Command("/bin/sh", "-c", "trap '' TERM; echo $$ > "+pidFile+"; sleep 30 & wait")
	mirror, err := startMirror(context.Background(), command, mirrorHandshakeTimeout)
	if err != nil {
		t.Fatal(err)
	}
	pid := helperPID(t, pidFile)
	for range 5 {
		mirror.Stop()
	}
	assertGone(t, pid)
}

func TestStopMirrorGroupAfterNaturalExitIsSafe(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	command := exec.Command("/bin/sh", "-c", "echo $$ > "+pidFile)
	mirror, err := startMirror(context.Background(), command, mirrorHandshakeTimeout)
	if err != nil {
		t.Fatal(err)
	}
	pid := helperPID(t, pidFile)
	assertGone(t, pid)
	for range 5 {
		mirror.Stop()
	}
}

func assertGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the mirror survived being stopped")
}
