//go:build !windows

package adb

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The supervisor sits in a process group of its own, so a signal meant for
// the terminal's foreground job does not end it, and one that does reach it
// takes the mirror along.
func TestMirrorSupervisorStopsItsMirrorWhenSignalled(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	mirror, err := startMirror(context.Background(), exec.Command("/bin/sh", "-c", "echo \"$$ $PPID\" > "+pidFile+"; exec sleep 30"), mirrorHandshakeTimeout)
	if err != nil {
		t.Fatal(err)
	}
	defer mirror.Stop()
	pid, supervisor := helperPIDPair(t, pidFile)
	if group, err := syscall.Getpgid(supervisor); err != nil || group != supervisor {
		t.Fatalf("supervisor process group = %d, %v; want its own %d", group, err, supervisor)
	}
	if err := syscall.Kill(supervisor, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	assertGone(t, pid)
	// Calling stop repeatedly after the supervisor exited must remain safe.
	for range 3 {
		mirror.Stop()
	}
}

// Property: launch failures must propagate as an error rather than being hidden
// behind a running supervisor process.
func TestStartMirrorReportsLaunchFailure(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist-scrcpy")
	mirror, err := startMirror(context.Background(), exec.Command(missing), mirrorHandshakeTimeout)
	if err == nil {
		if mirror != nil {
			mirror.Stop()
		}
		t.Fatal("startMirror succeeded for a missing executable")
	}
}

// Property: handshake latency must be independent of child lifetime (catches
// leaked stdout/status FDs inherited by the child).
func TestStartMirrorHandshakeDoesNotBlockOnLongLivedChild(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	started := time.Now()
	mirror, err := startMirror(context.Background(), exec.Command("/bin/sh", "-c", "echo $$ > "+pidFile+"; exec sleep 60"), mirrorHandshakeTimeout)
	if err != nil {
		t.Fatal(err)
	}
	defer mirror.Stop()
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("startMirror handshake took %v, expected immediate return", elapsed)
	}
	pid := helperPID(t, pidFile)
	mirror.Stop()
	assertGone(t, pid)
}

// Property: even if the supervisor itself is killed, the mirror it left
// behind is terminated instead of becoming an orphan.
func TestStartMirrorKillsGroupWhenSupervisorIsKilled(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	mirror, err := startMirror(context.Background(), exec.Command("/bin/sh", "-c", "echo \"$$ $PPID\" > "+pidFile+"; exec sleep 60"), mirrorHandshakeTimeout)
	if err != nil {
		t.Fatal(err)
	}
	pid, supervisor := helperPIDPair(t, pidFile)
	if err := syscall.Kill(supervisor, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	assertGone(t, pid)
	for range 3 {
		mirror.Stop()
	}
}

// Property: a supervisor that never completes the handshake fails the launch
// within the timeout instead of blocking forever.
func TestStartMirrorHandshakeTimesOut(t *testing.T) {
	t.Setenv("MOTTY_MIRROR_TEST_HANG", "1")
	started := time.Now()
	mirror, err := startMirror(context.Background(), exec.Command("/bin/sh", "-c", "sleep 60"), 150*time.Millisecond)
	if err == nil {
		if mirror != nil {
			mirror.Stop()
		}
		t.Fatal("startMirror succeeded without a handshake")
	}
	if !strings.Contains(err.Error(), "did not respond") {
		t.Fatalf("startMirror error = %v, want handshake timeout", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("handshake timeout took %v, expected about 150ms", elapsed)
	}
}

func helperPIDPair(t *testing.T, path string) (int, int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			fields := strings.Fields(string(data))
			if len(fields) == 2 {
				pid, err1 := strconv.Atoi(fields[0])
				ppid, err2 := strconv.Atoi(fields[1])
				if err1 == nil && err2 == nil && pid > 0 && ppid > 1 {
					return pid, ppid
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the mirror stand-in did not write pid and ppid")
	return 0, 0
}

func TestMirrorCleansUpHelpersAfterLeaderExits(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	mirror, err := startMirror(context.Background(), exec.Command("/bin/sh", "-c", `trap '' TERM; sleep 30 & echo $! > "$1"`, "mirror", pidFile), mirrorHandshakeTimeout)
	if err != nil {
		t.Fatal(err)
	}
	defer mirror.Stop()
	pid := helperPID(t, pidFile)
	assertGone(t, pid)
}

func TestMirrorReportsExitStatus(t *testing.T) {
	for _, code := range []int{0, 42} {
		m, err := startMirror(context.Background(), exec.Command("/bin/sh", "-c", "exit "+strconv.Itoa(code)), mirrorHandshakeTimeout)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Stop()
		select {
		case err := <-m.Done:
			if (code == 0 && err != nil) || (code != 0 && (err == nil || !strings.Contains(err.Error(), "42"))) {
				t.Fatalf("exit %d: %v", code, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no exit notification")
		}
	}
}
func TestMirrorCancelHandshake(t *testing.T) {
	t.Setenv("MOTTY_MIRROR_TEST_HANG", "1")
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err := startMirror(ctx, exec.Command("/bin/sleep", "20"), mirrorHandshakeTimeout)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestMirrorStopBoundsSuspendedSupervisor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pid")
	m, err := startMirror(context.Background(), exec.Command("/bin/sh", "-c", `echo "$$ $PPID" > "$1"; exec sleep 30`, "mirror", path), mirrorHandshakeTimeout)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	child, supervisor := helperPIDPair(t, path)
	if err := syscall.Kill(supervisor, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	m.Stop()
	assertGone(t, child)
	assertGone(t, supervisor)
}
