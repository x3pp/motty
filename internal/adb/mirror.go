package adb

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const MirrorSupervisorFlag = "--motty-adb-mirror-supervisor"
const mirrorHandshakeTimeout = 5 * time.Second

// Mirror reports process creation, not the arrival of the first video frame.
// Stop is idempotent. Done receives the exit result exactly once.
type Mirror struct {
	Stop func()
	Done <-chan error
	// Exited closes after reaping and can be observed without consuming Done.
	Exited <-chan struct{}
}

func mirrorStatus(line string) error {
	if msg, ok := strings.CutPrefix(line, "err:"); ok {
		return errors.New(strings.TrimSpace(msg))
	}
	pid, err := strconv.ParseUint(strings.TrimSuffix(strings.TrimPrefix(line, "ok "), "\n"), 10, 32)
	if err != nil || pid <= 1 || line != fmt.Sprintf("ok %d\n", pid) {
		return errors.New("adb: invalid mirror supervisor handshake")
	}
	return nil
}

func startMirror(ctx context.Context, command *exec.Cmd, timeout time.Duration) (*Mirror, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(command.Args) == 0 || command.Path == "" {
		return nil, errors.New("adb: missing mirror executable")
	}
	if command.Err != nil {
		return nil, command.Err
	}
	supervisor, err := os.Executable()
	if err != nil {
		return nil, err
	}
	args := append([]string{MirrorSupervisorFlag, command.Path}, command.Args[1:]...)
	process := exec.Command(supervisor, args...)
	configureMirrorSupervisor(process)
	process.Env = command.Env
	hold, err := process.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := process.StdoutPipe()
	if err != nil {
		_ = hold.Close()
		return nil, err
	}
	if err := process.Start(); err != nil {
		return nil, fmt.Errorf("start mirror supervisor: %w", err)
	}
	// Serialize forced stops with cleanup. Once Wait releases the group
	// leader's PID no call, including a delayed watchdog, can signal it again.
	kill := sync.OnceFunc(func() { killMirrorGroup(process.Process) })
	ready := make(chan error, 1)
	done := make(chan error, 1)
	exited := make(chan struct{})
	// Bound shutdown even if the supervisor has been suspended.
	var watchdog *time.Timer
	stop := sync.OnceFunc(func() {
		watchdog = time.AfterFunc(2*time.Second, kill)
		_ = hold.Close()
	})
	go func() {
		reader := bufio.NewReader(io.LimitReader(stdout, 4096))
		line, err := reader.ReadString('\n')
		if err == nil {
			err = mirrorStatus(line)
		}
		ready <- err
		if err == nil {
			line, err = reader.ReadString('\n')
			if err == nil && line != "done\n" {
				err = fmt.Errorf("adb: %s", strings.TrimSpace(line))
			}
		}
		kill()
		stop()
		watchdog.Stop()
		_ = process.Wait()
		close(exited)
		done <- err
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err = <-ready:
		if err == nil {
			return &Mirror{Stop: stop, Done: done, Exited: exited}, nil
		}
	case <-ctx.Done():
		err = ctx.Err()
	case <-timer.C:
		err = fmt.Errorf("mirror supervisor for %s did not respond within %s", command.Path, timeout)
	}
	stop()
	kill()
	<-exited
	return nil, fmt.Errorf("start scrcpy: %w", err)
}

// SuperviseMirror runs only in a dedicated self-exec process. Its stdin
// reaches EOF on explicit stop or parent death.
func SuperviseMirror(args []string) (int, bool) {
	if len(args) == 0 || args[0] != MirrorSupervisorFlag {
		return 0, false
	}
	fail := func(err error) (int, bool) { fmt.Fprintf(os.Stdout, "err:%v\n", err); return 1, true }
	if len(args) < 2 {
		return fail(errors.New("missing mirror command"))
	}
	asked := make(chan os.Signal, 1)
	signal.Notify(asked, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(asked)
	if err := prepareMirrorGroup(); err != nil {
		return fail(err)
	}
	cmd := exec.Command(args[1], args[2:]...)
	configureCommand(cmd)
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	eof := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, os.Stdin); close(eof) }()
	var exitErr error
	if _, err := fmt.Fprintf(os.Stdout, "ok %d\n", cmd.Process.Pid); err != nil {
		terminateMirror(cmd, exited)
	} else {
		select {
		case exitErr = <-exited:
		case <-eof:
			terminateMirror(cmd, exited)
		case <-asked:
			terminateMirror(cmd, exited)
		}
	}
	if exitErr != nil {
		fmt.Fprintf(os.Stdout, "scrcpy: %v\n", exitErr)
	} else {
		fmt.Fprintln(os.Stdout, "done")
	}
	// If Motty died, no parent remains to clean up surviving helpers.
	finishMirrorGroup()
	return 0, true
}
