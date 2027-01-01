package workbench

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/vivaui/viva/text"

	"motty/internal/adb"
)

// The device tab's screen-mirroring button, in the pane's tools.
var (
	adbHits      = tree.Feature("adb")
	hitADBMirror = tree.ID(adbHits, "mirror")
)

// clickADBMirror opens the active device tab's screen in scrcpy.
func (state *State) clickADBMirror() {
	session, ok := state.sessionByIDPointer(state.activeSessionID)
	if !ok || session.host.Protocol != protocolADB {
		return
	}
	state.launchADBMirror(session.host, true)
}

// scanADBDevices refreshes the host form's device list off the window thread.
// A wireless selector typed in the device field is connected first, since adb
// lists a wireless device only once it is connected. A result for a dialog
// that has since closed or loaded another host is ignored.
func (state *State) scanADBDevices() {
	editor := &state.editor
	if editor.adbScanning {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	editor.adbScanCancel = cancel
	editor.adbScanning = true
	editor.adbScanGeneration++
	generation := editor.adbScanGeneration
	state.dialogError = ""
	scan, selector := state.options.ADBDevices, editor.value(fieldAddress)
	go func() {
		devices, err := scan(ctx, selector)
		state.aiPost(func(state *State) {
			editor := &state.editor
			if generation != editor.adbScanGeneration || state.modal != modalNewHost {
				return
			}
			editor.adbScanning = false
			editor.adbScanCancel = nil
			switch {
			case err != nil:
				editor.adbDevices = devices
				state.dialogError = state.adbError(err, selector)
			case len(devices) == 0:
				editor.adbDevices = devices
				state.dialogError = state.messages.Tools.ADBNoDevices
			default:
				editor.adbDevices = devices
				// One connected device needs no choice: fill it in, unless the
				// user already typed a selector of their own.
				if len(devices) == 1 && devices[0].State == "device" && editor.value(fieldAddress) == "" {
					editor.address = text.Editor{}
					editor.address.Insert(devices[0].Serial)
					state.dialogError = ""
				}
			}
		})
	}()
}

// adbError explains a failed detection in the dialog.
func (state *State) adbError(err error, selector string) string {
	switch {
	case errors.Is(err, adb.ErrADBNotFound):
		return state.messages.Tools.ADBNotFound
	case errors.Is(err, adb.ErrDeviceOffline):
		return state.messages.Tools.ADBDeviceOffline
	case errors.Is(err, adb.ErrDeviceUnauthorized):
		return state.messages.Tools.ADBUnauthorized
	case errors.Is(err, adb.ErrConnectFailed):
		return fmt.Sprintf(state.messages.Tools.ADBConnectFailedFmt, selector)
	}
	return state.messages.Tools.ADBDiscoveryFailed
}

// Each request owns one lifetime. Only the window thread touches the map.
// The launch goroutine hands off Stop under mu even if the UI drops its post.
type adbMirror struct {
	sessionOwned  bool
	running       bool
	finished      chan struct{}
	processExited <-chan struct{}
	cancel        context.CancelFunc
	mu            sync.Mutex
	stop          func()
}

func (m *adbMirror) close() {
	m.cancel()
	m.mu.Lock()
	stop := m.stop
	m.stop = nil
	m.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// A device keeps the same selector when catalog records are merged.
func adbMirrorKey(host Host) string {
	return strings.TrimSpace(host.Address)
}

func (state *State) launchADBMirror(host Host, sessionOwned bool) {
	key := adbMirrorKey(host)
	if state.closed {
		return
	}
	if current := state.adbMirrors[key]; current != nil {
		current.mu.Lock()
		exited := current.processExited
		current.mu.Unlock()
		select {
		case <-current.finished:
		case <-exited:
		default:
			return
		}
		current.close()
	}
	if state.adbMirrors == nil {
		state.adbMirrorExits = make(map[string]<-chan struct{})
		state.adbMirrors = make(map[string]*adbMirror)
	}
	ctx, cancel := context.WithCancel(context.Background())
	request := &adbMirror{cancel: cancel, sessionOwned: sessionOwned, finished: make(chan struct{})}
	previous := state.adbMirrorExits[key]
	state.adbMirrorExits[key] = request.finished
	state.adbMirrors[key] = request
	launch := state.options.LaunchADBMirror
	go func() {
		// Preserve the exit barrier across canceled and superseded requests.
		if previous != nil {
			<-previous
		}
		var process *adb.Mirror
		err := ctx.Err()
		if err == nil {
			process, err = launch(ctx, host.Address)
		}
		if err == nil {
			request.mu.Lock()
			if ctx.Err() != nil {
				request.mu.Unlock()
				process.Stop()
			} else {
				request.processExited = process.Exited
				request.stop = process.Stop
				request.mu.Unlock()
				if !state.aiPost(func(state *State) {
					if state.adbMirrors[key] != request {
						return
					}
					if request.sessionOwned && !state.hostSessionOpen(key) {
						state.closeADBHostMirror(key)
						return
					}
					request.running = true
					state.showActionInfo(state.messages.Tools.ADBMirror, fmt.Sprintf(state.messages.Tools.ADBMirrorLaunchedFmt, host.Label))
				}) {
					request.close()
				}
			}
			if process.Done != nil {
				err = <-process.Done
			} else {
				<-ctx.Done()
			}
		}
		close(request.finished)
		state.aiPost(func(state *State) {
			if state.adbMirrorExits[key] == request.finished {
				delete(state.adbMirrorExits, key)
			}
			if state.adbMirrors[key] != request {
				return
			}
			delete(state.adbMirrors, key)
			cancel()
			if err != nil {
				for i := range state.sessions {
					session := &state.sessions[i]
					if session.host.Protocol == protocolADB && adbMirrorKey(session.host) == key {
						session.mirrorOpened = false
					}
				}
				detail := state.adbMirrorError(err)
				if errors.Is(err, adb.ErrConnectFailed) {
					detail = state.adbError(err, host.Address)
				}
				state.showActionFailure(state.messages.Tools.ADBMirror, err, detail)
			}
		})
	}()
}

// hostSessionOpen reports whether a session of the host is still open.
func (state *State) hostSessionOpen(key string) bool {
	for index := range state.sessions {
		if host := state.sessions[index].host; host.Protocol == protocolADB && adbMirrorKey(host) == key {
			return true
		}
	}
	return false
}

// closeADBHostMirror closes the host's mirror once none of its sessions is
// open any more. A mirror opened from the host's menu, with no session open
// at the time, is left to close with Motty.
func (state *State) closeADBHostMirror(key string) {
	mirror, ok := state.adbMirrors[key]
	if !ok || !mirror.sessionOwned || state.hostSessionOpen(key) {
		return
	}
	mirror.close()
	delete(state.adbMirrors, key)
}

// pruneADBHostMirrors closes any session-owned external mirror whose host no
// longer has an open session in this window.
func (state *State) pruneADBHostMirrors() {
	for key := range state.adbMirrors {
		state.closeADBHostMirror(key)
	}
}

func (state *State) stopExternalADBMirrors() {
	for key, mirror := range state.adbMirrors {
		delete(state.adbMirrors, key)
		mirror.close()
	}
}

// adbMirrorError explains a launch that failed.
func (state *State) adbMirrorError(err error) string {
	switch {
	case errors.Is(err, adb.ErrScrcpyNotFound):
		return state.messages.Tools.ADBScrcpyNotFound
	case errors.Is(err, adb.ErrADBNotFound):
		return state.messages.Tools.ADBNotFound
	default:
		return state.messages.Tools.ADBMirrorFailed
	}
}
