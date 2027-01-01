//go:build windows

package adb

import (
	"testing"

	"golang.org/x/sys/windows"
)

func assertGone(t *testing.T, pid int) {
	t.Helper()
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return // no such process
	}
	defer windows.CloseHandle(handle)
	event, err := windows.WaitForSingleObject(handle, 5000)
	if err == nil && event == windows.WAIT_OBJECT_0 {
		return
	}
	t.Fatalf("the mirror survived being stopped: event=%v err=%v", event, err)
}

func TestMirrorJobRejectsInvalidProcess(t *testing.T) {
	if err := joinMirrorJob(0); err == nil {
		t.Fatal("failed job assignment reported success")
	}
}
