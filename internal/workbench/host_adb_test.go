package workbench

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"

	"motty/internal/adb"
	"motty/internal/sshconn"
	layoutcore "motty/internal/workspace"
)

func TestADBExternalMirrorStopsWithMotty(t *testing.T) {
	options := testOptions(t)
	stopped := make(chan struct{}, 1)
	options.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
		return &adb.Mirror{Stop: func() { stopped <- struct{}{} }}, nil
	}
	state := newTestState(t, options)
	host := addStreamHost(state, Host{Protocol: protocolADB, Address: "R58M123", Label: "Phone"})
	state.launchADBMirror(host, false)
	waitUntil(t, state, "external mirror launch", func() bool { return len(state.adbMirrors) == 1 && mirrorsSettled(state) })
	state.Close()
	select {
	case <-stopped:
	default:
		t.Fatal("external scrcpy was not stopped with Motty")
	}
}

// Closing one pane of a split leaves the host's mirror to the pane that is
// still open; closing the last one closes the mirror.
func TestADBClosingSplitPanesClosesTheMirrorWithTheLastOne(t *testing.T) {
	options := testOptions(t)
	stopped := 0
	options.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
		return &adb.Mirror{Stop: func() { stopped++ }}, nil
	}
	options.ADBConn = func(Host, func()) Connection {
		return &streamConn{status: sshconn.Status{Version: 1, Phase: sshconn.PhaseConnecting}, cancel: func() {}}
	}
	state := newTestState(t, options)
	host := addStreamHost(state, Host{Protocol: protocolADB, Address: "R58M123", Label: "Phone"})
	openHost(state)
	workspace := state.deck.ActiveWorkspace()
	openHostInSplit(t, state, host.ID, layoutcore.Horizontal)
	if len(state.deck.Panes(workspace, nil)) != 2 || len(state.sessions) != 2 {
		t.Fatalf("panes = %d, sessions = %d; want 2 and 2", len(state.deck.Panes(workspace, nil)), len(state.sessions))
	}
	first := state.sessions[0]
	state.launchADBMirror(first.host, true)
	waitUntil(t, state, "external mirror launch", func() bool { return len(state.adbMirrors) == 1 && mirrorsSettled(state) })
	// The same request the pane's close button makes.
	state.requestCloseSession(first.ID)
	waitUntil(t, state, "pane close", func() bool { return len(state.sessions) == 1 })
	if len(state.deck.Panes(workspace, nil)) != 1 {
		t.Fatalf("panes after one close = %d, want 1", len(state.deck.Panes(workspace, nil)))
	}
	if stopped != 0 || len(state.adbMirrors) != 1 {
		t.Fatalf("stopped = %d, mirrors left = %d; want 0 and 1", stopped, len(state.adbMirrors))
	}
	state.requestCloseSession(state.sessions[0].ID)
	waitUntil(t, state, "last pane close", func() bool { return len(state.adbMirrors) == 0 })
	if len(state.sessions) != 0 || stopped != 1 {
		t.Fatalf("sessions = %d, stopped = %d; want 0 and 1", len(state.sessions), stopped)
	}
}

// A tab that moves to another window takes its session with it; the scrcpy
// window, like the port forwards, belongs to the window it leaves.
func TestADBExternalMirrorStopsWhenItsTabLeavesTheWindow(t *testing.T) {
	options := testOptions(t)
	stopped := make(chan struct{}, 1)
	options.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
		return &adb.Mirror{Stop: func() { stopped <- struct{}{} }}, nil
	}
	state := newTestState(t, options)
	addStreamHost(state, Host{Protocol: protocolADB, Address: "R58M123", Label: "Phone"})
	openHost(state)
	if len(state.sessions) != 1 || state.sessions[0].host.Protocol != protocolADB {
		t.Fatalf("sessions = %#v", state.sessions)
	}
	session := state.sessions[0]
	state.launchADBMirror(session.host, true)
	waitUntil(t, state, "external mirror launch", func() bool { return len(state.adbMirrors) == 1 && mirrorsSettled(state) })
	peer := newTestState(t, testOptions(t))
	state.moveTabOut(tabDrag{workspace: state.deck.ActiveWorkspace(), peer: peer, drop: tabDrop{kind: dropReorder}})
	if len(peer.sessions) == 0 {
		t.Fatal("the tab did not leave its window")
	}
	if len(state.adbMirrors) != 0 {
		t.Fatal("a tab that left the window kept its external scrcpy here")
	}
	select {
	case <-stopped:
	default:
		t.Fatal("the external scrcpy was not stopped with its window")
	}
}

func TestADBExternalMirrorStaysUntilTheLastSessionOfItsHostCloses(t *testing.T) {
	options := testOptions(t)
	stopped := make(chan struct{}, 1)
	options.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
		return &adb.Mirror{Stop: func() { stopped <- struct{}{} }}, nil
	}
	state := newTestState(t, options)
	host := addStreamHost(state, Host{Protocol: protocolADB, Address: "R58M123", Label: "Phone"})
	const first, second = 7, 8
	state.sessions = append(state.sessions, Session{ID: first, host: host}, Session{ID: second, host: host})
	state.launchADBMirror(host, true)
	waitUntil(t, state, "external mirror launch", func() bool { return len(state.adbMirrors) == 1 && mirrorsSettled(state) })
	// Another pane of the same host keeps its mirror.
	state.closeSession(first)
	if len(state.adbMirrors) != 1 {
		t.Fatal("closing one pane of the host closed its external scrcpy")
	}
	select {
	case <-stopped:
		t.Fatal("the external scrcpy was stopped with a pane that was not its last")
	default:
	}
	state.closeSession(second)
	if len(state.adbMirrors) != 0 {
		t.Fatal("closing the last pane of the host left its external scrcpy open")
	}
	select {
	case <-stopped:
	default:
		t.Fatal("the last pane's external scrcpy was not stopped")
	}
}

// A mirror opened from the host's menu, while no session of the host is open,
// stays until Motty closes it.
func TestADBExternalMirrorFromTheHostMenuStaysWithoutASession(t *testing.T) {
	options := testOptions(t)
	stopped := make(chan struct{}, 1)
	options.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
		return &adb.Mirror{Stop: func() { stopped <- struct{}{} }}, nil
	}
	state := newTestState(t, options)
	host := addStreamHost(state, Host{Protocol: protocolADB, Address: "R58M123", Label: "Phone"})
	state.launchADBMirror(host, false)
	waitUntil(t, state, "external mirror launch", func() bool { return len(state.adbMirrors) == 1 && mirrorsSettled(state) })
	state.closeADBHostMirror(adbMirrorKey(host))
	if len(state.adbMirrors) != 1 {
		t.Fatal("a mirror opened from the host's menu was closed with no session open")
	}
}

func TestADBExternalMirrorOpeningWhenTheWindowClosesIsStopped(t *testing.T) {
	options := testOptions(t)
	stopped := make(chan struct{}, 1)
	entered := make(chan struct{})
	release := make(chan struct{})
	options.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
		close(entered)
		<-release
		return &adb.Mirror{Stop: func() { stopped <- struct{}{} }}, nil
	}
	state := newTestState(t, options)
	host := addStreamHost(state, Host{Protocol: protocolADB, Address: "R58M123", Label: "Phone"})
	state.launchADBMirror(host, false)
	<-entered
	state.Close()
	close(release)
	waitUntil(t, state, "external mirror launch", func() bool {
		select {
		case <-stopped:
			return true
		default:
			return false
		}
	})
}

func TestADBExternalMirrorClosesWithASessionThatEndsWhileItOpens(t *testing.T) {
	options := testOptions(t)
	stopped := make(chan struct{}, 1)
	release := make(chan struct{})
	options.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
		<-release
		return &adb.Mirror{Stop: func() { stopped <- struct{}{} }}, nil
	}
	state := newTestState(t, options)
	host := Host{Protocol: protocolADB, Address: "R58M123", Label: "Phone"}
	state.launchADBMirror(host, true)
	close(release)
	waitUntil(t, state, "external mirror launch", func() bool {
		select {
		case <-stopped:
			return len(state.adbMirrors) == 0
		default:
			return false
		}
	})
}

func TestADBExternalMirrorStopsWhenRestoreSessionsDropsTheHost(t *testing.T) {
	options := testOptions(t)
	stopped := make(map[string]int)
	options.LaunchADBMirror = func(_ context.Context, serial string) (*adb.Mirror, error) {
		return &adb.Mirror{Stop: func() { stopped[serial]++ }}, nil
	}
	state := newTestState(t, options)
	sessionHost := addStreamHost(state, Host{Protocol: protocolADB, Address: "R58M123", Label: "Phone"})
	menuHost := addStreamHost(state, Host{Protocol: protocolADB, Address: "R58M999", Label: "Tablet"})
	state.sessions = append(state.sessions, Session{ID: 7, host: sessionHost})

	state.launchADBMirror(sessionHost, true)
	state.launchADBMirror(menuHost, false)
	waitUntil(t, state, "external mirror launches", func() bool { return len(state.adbMirrors) == 2 && mirrorsSettled(state) })

	state.restoreSessions(nil, 0)
	if stopped["R58M123"] != 1 {
		t.Fatalf("session-owned mirror stopped = %d, want 1", stopped["R58M123"])
	}
	if stopped["R58M999"] != 0 {
		t.Fatalf("menu-opened mirror stopped = %d, want 0", stopped["R58M999"])
	}
	if len(state.adbMirrors) != 1 {
		t.Fatalf("remaining mirrors = %d, want 1", len(state.adbMirrors))
	}
}

func TestADBExternalMirrorReusesRunningMirror(t *testing.T) {
	options := testOptions(t)
	var launched atomic.Int32
	var stops [2]atomic.Int32
	options.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
		idx := int(launched.Add(1) - 1)
		return &adb.Mirror{Stop: func() { stops[idx].Add(1) }}, nil
	}
	state := newTestState(t, options)
	host := addStreamHost(state, Host{Protocol: protocolADB, Address: "R58M123", Label: "Phone"})
	state.sessions = append(state.sessions, Session{ID: 7, host: host})

	state.launchADBMirror(host, true)
	waitUntil(t, state, "first mirror launch", func() bool { return len(state.adbMirrors) == 1 && mirrorsSettled(state) })
	state.launchADBMirror(host, true)
	if launched.Load() != 1 || stops[0].Load() != 0 {
		t.Fatal("duplicate launch interrupted existing mirror")
	}
}

func mirrorsSettled(state *State) bool {
	for _, m := range state.adbMirrors {
		if !m.running {
			return false
		}
	}
	return true
}

// Regression test for invariant I1: if a mirror finishes launching and aiPost
// enqueues its callback right before State.Close() sets callbacksClosed=true
// (causing the queued callback to be dropped), the mirror must still be stopped.
func TestADBExternalMirrorStopsWhenCloseRacesQueuedPostCallback(t *testing.T) {
	options := testOptions(t)
	var mu sync.Mutex
	var queued []func()
	enqueued := make(chan struct{}, 1)
	options.Post = func(fn func()) {
		mu.Lock()
		queued = append(queued, fn)
		mu.Unlock()
		select {
		case enqueued <- struct{}{}:
		default:
		}
	}
	var stopped atomic.Int32
	options.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
		return &adb.Mirror{Stop: func() { stopped.Add(1) }}, nil
	}
	state := newTestState(t, options)
	host := addStreamHost(state, Host{Protocol: protocolADB, Address: "R58M123", Label: "Phone"})
	state.launchADBMirror(host, false)
	<-enqueued

	// Window closes before the event loop runs the queued callback.
	state.Close()
	if got := stopped.Load(); got != 1 {
		t.Fatalf("stopped after Close() = %d, want 1", got)
	}
	// Running the queued callback afterwards must be a safe no-op.
	mu.Lock()
	callbacks := append([]func(){}, queued...)
	mu.Unlock()
	for _, fn := range callbacks {
		fn()
	}
	if got := stopped.Load(); got != 1 {
		t.Fatalf("stopped after dropped callback = %d, want 1", got)
	}
}

// Model-based property test: randomly interleave session opens/closes, mirror
// launches (session-owned and menu-owned), restoreSessions, and final Close,
// asserting at every step that live mirrors match the reference model and no
// mirror is ever leaked or double-stopped.
func TestADBExternalMirrorStateMachineProperty(t *testing.T) {
	options := testOptions(t)
	var nextMirrorID atomic.Int32
	var stopCounts sync.Map // mirrorID (int32) -> *atomic.Int32
	options.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
		id := nextMirrorID.Add(1)
		counter := &atomic.Int32{}
		stopCounts.Store(id, counter)
		return &adb.Mirror{Stop: func() { counter.Add(1) }}, nil
	}
	state := newTestState(t, options)
	hosts := []Host{
		addStreamHost(state, Host{Protocol: protocolADB, Address: "R58M001", Label: "Phone1"}),
		addStreamHost(state, Host{Protocol: protocolADB, Address: "R58M002", Label: "Phone2"}),
		addStreamHost(state, Host{Protocol: protocolADB, Address: "R58M003", Label: "Phone3"}),
	}

	type modelMirror struct {
		sessionOwned bool
	}
	modelSessions := make(map[uint32]string) // sessionID -> mirrorKey
	modelMirrors := make(map[string]modelMirror)
	hasModelSession := func(key string) bool {
		for _, k := range modelSessions {
			if k == key {
				return true
			}
		}
		return false
	}

	rng := rand.New(rand.NewPCG(42, 99))
	var nextSessionID uint32 = 100
	for step := range 1000 {
		h := hosts[rng.IntN(len(hosts))]
		key := adbMirrorKey(h)
		switch rng.IntN(5) {
		case 0: // open session
			id := nextSessionID
			nextSessionID++
			state.sessions = append(state.sessions, Session{ID: id, host: h})
			modelSessions[id] = key
		case 1: // close random session
			if len(state.sessions) == 0 {
				continue
			}
			idx := rng.IntN(len(state.sessions))
			id := state.sessions[idx].ID
			sKey := adbMirrorKey(state.sessions[idx].host)
			state.closeSession(id)
			delete(modelSessions, id)
			if m, ok := modelMirrors[sKey]; ok && m.sessionOwned && !hasModelSession(sKey) {
				delete(modelMirrors, sKey)
			}
		case 2: // launch session-owned mirror
			state.launchADBMirror(h, true)
			waitUntil(t, state, "property mirror launch", func() bool { return mirrorsSettled(state) })
			if _, exists := modelMirrors[key]; !exists && hasModelSession(key) {
				modelMirrors[key] = modelMirror{sessionOwned: true}
			}
		case 3: // launch menu-owned mirror
			state.launchADBMirror(h, false)
			waitUntil(t, state, "property menu mirror launch", func() bool { return mirrorsSettled(state) })
			if _, exists := modelMirrors[key]; !exists {
				modelMirrors[key] = modelMirror{sessionOwned: false}
			}
		case 4: // restoreSessions clears sessions
			state.restoreSessions(nil, 0)
			clear(modelSessions)
			for k, m := range modelMirrors {
				if m.sessionOwned {
					delete(modelMirrors, k)
				}
			}
		}

		// Assert invariant: state.adbMirrors matches modelMirrors exactly.
		if len(state.adbMirrors) != len(modelMirrors) {
			t.Fatalf("step %d: live mirrors = %d, want %d", step, len(state.adbMirrors), len(modelMirrors))
		}
		for k, want := range modelMirrors {
			got, ok := state.adbMirrors[k]
			if !ok || got.sessionOwned != want.sessionOwned {
				t.Fatalf("step %d: key %q got=%+v ok=%v want=%+v", step, k, got, ok, want)
			}
		}
	}

	// Final invariant: Close() stops every mirror ever launched exactly once.
	state.Close()
	if len(state.adbMirrors) != 0 {
		t.Fatalf("mirrors remaining after Close = %d", len(state.adbMirrors))
	}
	stopCounts.Range(func(k, v any) bool {
		if got := v.(*atomic.Int32).Load(); got != 1 {
			t.Errorf("mirror %v stopped %d times, want 1", k, got)
		}
		return true
	})
}

func TestADBMirrorIgnoresOtherProtocolsAtSameAddress(t *testing.T) {
	state := &State{sessions: []Session{{host: Host{Protocol: protocolSSH, Address: "device"}}}}
	if state.hostSessionOpen(adbMirrorKey(Host{Address: "device"})) {
		t.Fatal("an SSH session kept the ADB mirror alive")
	}
}

func TestADBMirrorReopenRejectsCanceledLaunch(t *testing.T) {
	opts := testOptions(t)
	started := make(chan context.Context, 1)
	release := make(chan struct{})
	var calls, staleStops atomic.Int32
	opts.LaunchADBMirror = func(ctx context.Context, _ string) (*adb.Mirror, error) {
		if calls.Add(1) == 1 {
			started <- ctx
			<-release
			return &adb.Mirror{Stop: func() { staleStops.Add(1) }}, nil
		}
		return &adb.Mirror{Stop: func() {}}, nil
	}
	s := newTestState(t, opts)
	h := Host{Protocol: protocolADB, Address: "phone"}
	s.sessions = []Session{{ID: 41, host: h}}
	s.launchADBMirror(h, true)
	waitUntil(t, s, "old launch", func() bool { return len(started) > 0 })
	old := <-started
	s.closeSession(41)
	s.sessions = append(s.sessions, Session{ID: 42, host: h})
	s.launchADBMirror(h, true)
	close(release)
	waitUntil(t, s, "new launch", func() bool { return calls.Load() == 2 && mirrorsSettled(s) })
	current := s.adbMirrors[adbMirrorKey(h)]
	if old.Err() == nil {
		t.Fatal("old launch not canceled")
	}
	waitUntil(t, s, "stale cleanup", func() bool { return staleStops.Load() == 1 })
	if current == nil || s.adbMirrors[adbMirrorKey(h)] != current {
		t.Fatal("late result replaced the new mirror")
	}
}

func TestADBMirrorExitFeedbackAndRetry(t *testing.T) {
	opts := testOptions(t)
	done := make(chan error, 1)
	opts.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
		return &adb.Mirror{Stop: func() {}, Done: done}, nil
	}
	s := newTestState(t, opts)
	h := Host{Protocol: protocolADB, Address: "phone"}
	for _, exit := range []error{errors.New("exit status 42"), nil} {
		s.launchADBMirror(h, false)
		waitUntil(t, s, "started", func() bool { return mirrorsSettled(s) })
		done <- exit
		waitUntil(t, s, "exited", func() bool { return len(s.adbMirrors) == 0 })
		if (s.status == s.messages.Tools.ADBMirrorFailed) != (exit != nil) {
			t.Fatalf("exit %v: %q", exit, s.status)
		}
	}
}

func TestADBMirrorLateExitCannotDeleteReplacement(t *testing.T) {
	opts := testOptions(t)
	posts := make(chan func(), 8)
	opts.Post = func(f func()) { posts <- f }
	done := make(chan error, 1)
	defer close(done)
	opts.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
		return &adb.Mirror{Stop: func() {}, Done: done}, nil
	}
	s := newTestState(t, opts)
	h := Host{Protocol: protocolADB, Address: "device", CatalogID: "phone"}
	s.sessions = []Session{{ID: 1, host: h}}
	s.launchADBMirror(h, true)
	waitUntil(t, s, "start callback", func() bool { return len(posts) > 0 })
	(<-posts)()
	done <- errors.New("obsolete exit")
	waitUntil(t, s, "exit callback", func() bool { return len(posts) > 0 })
	oldExit := <-posts
	s.sessions = nil
	s.closeADBHostMirror(adbMirrorKey(h))
	s.launchADBMirror(h, false)
	oldExit()
	if s.adbMirrors[adbMirrorKey(h)] == nil || s.status == s.messages.Tools.ADBMirrorFailed {
		t.Fatal("late exit affected replacement")
	}

}

func TestADBMirrorEditCancelsOldEndpoint(t *testing.T) {
	opts := testOptions(t)
	entered := make(chan context.Context, 1)
	opts.LaunchADBMirror = func(ctx context.Context, _ string) (*adb.Mirror, error) {
		entered <- ctx
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s := newTestState(t, opts)
	h := addStreamHost(s, Host{Protocol: protocolADB, Address: "phone", Label: "Android"})
	s.save()
	h = s.hosts[len(s.hosts)-1]
	s.launchADBMirror(h, false)
	waitUntil(t, s, "pending mirror", func() bool { return len(entered) > 0 })
	ctx := <-entered
	updated := h
	updated.Address = "tablet"
	if err := s.saveEditedHost(updated, h, true); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil || len(s.adbMirrors) != 0 {
		t.Fatal("edit retained the pending mirror for the old device")
	}
}
