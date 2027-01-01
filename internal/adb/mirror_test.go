package adb

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLaunchStopClosesTheMirror(t *testing.T) {
	executable := helperExecutable(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	t.Setenv("MOTTY_SCRCPY_HELPER", "1")
	t.Setenv("MOTTY_SCRCPY_MARKER", filepath.Join(t.TempDir(), "scrcpy"))
	t.Setenv("MOTTY_SCRCPY_PID", pidFile)
	mirror, err := (Client{ADB: executable, Scrcpy: executable}).Launch(context.Background(), "R58M123")
	if err != nil {
		t.Fatal(err)
	}
	if mirror == nil {
		t.Fatal("Launch returned no way to stop the mirror")
	}
	pid := helperPID(t, pidFile)
	mirror.Stop()
	assertGone(t, pid)
}

func helperPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil && len(data) > 0 {
			pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the mirror stand-in did not start")
	return 0
}

func TestLaunchFailsIfADBServerCannotStart(t *testing.T) {
	executable := helperExecutable(t)
	t.Setenv("MOTTY_ADB_START_FAIL", "1")
	t.Setenv("MOTTY_SCRCPY_HELPER", "1")
	mirror, err := (Client{ADB: executable, Scrcpy: executable}).Launch(context.Background(), "R58M123")
	if err == nil {
		mirror.Stop()
		t.Fatal("launched a mirror without a working shared adb server")
	}
}

func TestMirrorRejectsInvalidHandshake(t *testing.T) {
	for _, line := range []string{"ok", "ok 0\n", "ok -1\n", "ok abc\n", "ok 3 extra\n", "ok 2", "ok 1\n", "ok 4294967296\n"} {
		if mirrorStatus(line) == nil {
			t.Errorf("accepted %q", line)
		}
	}
}

func TestMirrorRejectsUnavailableWirelessDevices(t *testing.T) {
	exe := helperExecutable(t)
	for _, status := range []string{"", "offline", "unauthorized"} {
		devices := ""
		if status != "" {
			devices = "192.168.1.8:5555 " + status + "\n"
		}
		t.Setenv("MOTTY_ADB_HELPER_DEVICES", devices)
		m, err := (Client{ADB: exe, Scrcpy: exe}).Launch(context.Background(), "192.168.1.8:5555")
		if m != nil {
			m.Stop()
		}
		if !errors.Is(err, ErrConnectFailed) || !strings.Contains(err.Error(), status) {
			t.Fatalf("%q: %v", status, err)
		}
	}
}

func TestMirrorStopIncludesFirstGrandchild(t *testing.T) {
	exe := helperExecutable(t)
	path := filepath.Join(t.TempDir(), "helper")
	m, err := startMirror(context.Background(), exec.Command(exe, "--spawn-helper", path), mirrorHandshakeTimeout)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Stop()
	pid := helperPID(t, path)
	m.Stop()
	assertGone(t, pid)
}

func TestMirrorCancelsBlockedConnect(t *testing.T) {
	exe := helperExecutable(t)
	path := filepath.Join(t.TempDir(), "connect")
	t.Setenv("MOTTY_ADB_HANG", path)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		m, err := (Client{ADB: exe, Scrcpy: exe}).Launch(ctx, "192.168.1.8:5555")
		if m != nil {
			m.Stop()
		}
		result <- err
	}()
	pid := helperPID(t, path)
	cancel()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("canceled connect succeeded")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("connect ignored cancellation")
	}
	assertGone(t, pid)
}

func TestMirrorSupervisorCrashesBeforeHandshake(t *testing.T) {
	exe := helperExecutable(t)
	path := filepath.Join(t.TempDir(), "early")
	t.Setenv("MOTTY_MIRROR_CRASH", path)
	m, err := startMirror(context.Background(), exec.Command(exe, "--helper-sleep"), mirrorHandshakeTimeout)
	if err == nil {
		m.Stop()
		t.Fatal("missing handshake accepted")
	}
	assertGone(t, helperPID(t, path))
}

func TestMirrorParentDeathClosesChild(t *testing.T) {
	if os.Getenv("MOTTY_TEST_PARENT_PID_FILE") != "" {
		m, err := startMirror(context.Background(), exec.Command(os.Args[0], "--serial", "phone"), mirrorHandshakeTimeout)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Stop()
		<-m.Done
		return
	}
	path := filepath.Join(t.TempDir(), "child")
	parent := exec.Command(os.Args[0], "-test.run=^TestMirrorParentDeathClosesChild$")
	parent.Env = append(os.Environ(), "MOTTY_TEST_PARENT_PID_FILE="+path, "MOTTY_SCRCPY_HELPER=1", "MOTTY_SCRCPY_PID="+path)
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = parent.Process.Kill(); _ = parent.Wait() }()
	child := helperPID(t, path)
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	assertGone(t, child)
}
