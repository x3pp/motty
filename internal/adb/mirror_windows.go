//go:build windows

package adb

import (
	"os"
	"os/exec"
	"unsafe"

	"golang.org/x/sys/windows"
)

func configureMirrorSupervisor(cmd *exec.Cmd) { configureCommand(cmd) }

// Join the job before spawning scrcpy so even its first child inherits it.
// The non-inheritable handle lives until the supervisor process exits.
// Closing it earlier would terminate the supervisor itself.
func prepareMirrorGroup() error {
	return joinMirrorJob(windows.CurrentProcess())
}

func joinMirrorJob(process windows.Handle) error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return err
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE},
	}
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	if err == nil {
		err = windows.AssignProcessToJobObject(job, process)
	}
	if err != nil {
		_ = windows.CloseHandle(job)
	}
	return err
}

func terminateMirror(cmd *exec.Cmd, exited <-chan error) {
	_ = cmd.Process.Kill()
	<-exited
}

func killMirrorGroup(supervisor *os.Process) {
	_ = supervisor.Kill()
}

func finishMirrorGroup() {} // Process exit closes the job.
