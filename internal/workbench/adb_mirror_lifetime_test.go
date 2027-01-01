package workbench

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vivaui/viva/gfx"
	"motty/internal/adb"
	"motty/internal/sshconn"
)

func TestADBMirrorCatalogMergeAndWindowRollback(t *testing.T) {
	for _, mode := range []string{"rollback", "rejectDock", "merge"} {
		t.Run(mode, func(t *testing.T) {
			opts := testOptions(t)
			opts.Group = &Group{}
			attempted := false
			opts.TearOff = func(gfx.Point, func(*State)) error { attempted = true; return errors.New("test rollback") }
			var stops atomic.Int32
			opts.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
				return &adb.Mirror{Stop: func() { stops.Add(1) }}, nil
			}
			s := newTestState(t, opts)
			h := addStreamHost(s, Host{CatalogID: "zz-original", Protocol: protocolADB, Address: "R58M123", Label: "Phone"})
			openHost(s)
			if len(s.sessions) != 1 {
				t.Fatal("setup")
			}
			s.launchADBMirror(s.sessions[0].host, true)
			waitUntil(t, s, "mirror running", func() bool { return len(s.adbMirrors) == 1 && mirrorsSettled(s) })
			if mode == "rollback" {
				s.workspaceTabs = s.deck.Workspaces(nil)
				s.tearOffTab(s.deck.ActiveWorkspace(), gfx.Point{})
				if !attempted || len(s.sessions) != 1 {
					t.Fatal("rollback not exercised")
				}
				if stops.Load() != 0 || len(s.adbMirrors) != 1 {
					t.Fatalf("after failed tear-off: sessions=%d stops=%d mirrors=%d", len(s.sessions), stops.Load(), len(s.adbMirrors))
				}
			} else if mode == "rejectDock" {
				peer := newTestState(t, testOptions(t))
				addStreamHost(peer, Host{Protocol: protocolADB, Address: "other"})
				openHost(peer)
				s.moveTabOut(tabDrag{workspace: s.deck.ActiveWorkspace(), peer: peer, drop: tabDrop{kind: dropDock, pane: 999999}})
				if len(s.sessions) != 1 || len(peer.sessions) != 1 || stops.Load() != 0 {
					t.Fatal("rejected dock did not preserve session and mirror")
				}
			} else {
				saved := s.snapshot()
				dup := savedHostFromHost(h)
				dup.ID = "aa-winner"
				saved.Hosts = append(saved.Hosts, dup)
				s.restoreShared(saved)
				if s.sessions[0].host.CatalogID != dup.ID {
					t.Fatalf("merge not exercised: %s", s.sessions[0].host.CatalogID)
				}
				s.closeSession(s.sessions[0].ID)
				if len(s.adbMirrors) != 0 || stops.Load() != 1 {
					t.Fatalf("after merge and close: sessions=%d stops=%d mirrors=%d", len(s.sessions), stops.Load(), len(s.adbMirrors))
				}
			}
		})
	}
}
func TestADBMirrorRetryBeforeExitCallback(t *testing.T) {
	opts := testOptions(t)
	q := make(chan func(), 8)
	opts.Post = func(f func()) { q <- f }
	done := make(chan error, 1)
	var launches atomic.Int32
	opts.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
		launches.Add(1)
		return &adb.Mirror{Stop: func() {}, Done: done}, nil
	}
	s := newTestState(t, opts)
	defer close(done)
	h := Host{Protocol: protocolADB, Address: "phone"}
	s.launchADBMirror(h, false)
	waitUntil(t, s, "start", func() bool { return len(q) > 0 })
	(<-q)()
	done <- nil
	waitUntil(t, s, "exit", func() bool { return len(q) > 0 })
	s.launchADBMirror(h, false)
	(<-q)()
	if len(s.adbMirrors) == 0 {
		t.Fatalf("retry lost, launches=%d, mirrors=0", launches.Load())
	}
}

func TestADBMirrorReopenWaitsForProcessExit(t *testing.T) {
	opts := testOptions(t)
	done := make(chan error, 1)
	started := make(chan struct{}, 2)
	opts.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
		started <- struct{}{}
		return &adb.Mirror{Done: done, Stop: func() {}}, nil
	}
	s := newTestState(t, opts)
	defer close(done)
	h := Host{Protocol: protocolADB, Address: "phone"}
	s.sessions = []Session{{ID: 1, host: h}}
	s.launchADBMirror(h, true)
	waitUntil(t, s, "first mirror", func() bool { return mirrorsSettled(s) })
	<-started
	s.closeSession(1)
	s.launchADBMirror(h, false)
	select {
	case <-started:
		t.Fatal("started twice before exit")
	case <-time.After(50 * time.Millisecond):
	}
	done <- nil
	waitUntil(t, s, "replacement", func() bool { return mirrorsSettled(s) && len(started) == 1 })
}

func TestADBAutoMirrorRetriesOnlyAfterFailure(t *testing.T) {
	for _, failed := range []bool{false, true} {
		opts := testOptions(t)
		done := make(chan error, 1)
		var calls atomic.Int32
		opts.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
			if calls.Add(1) == 1 && failed {
				return nil, errors.New("launch failed")
			}
			return &adb.Mirror{Stop: func() {}, Done: done}, nil
		}
		s := newTestState(t, opts)
		h := addStreamHost(s, Host{Protocol: protocolADB, Address: "device", AutoMirror: true})
		openHost(s)
		sess := &s.sessions[0]
		sess.host = h
		sess.phase = sshconn.PhaseConnecting
		s.apply(sess, sshconn.Status{Phase: sshconn.PhaseConnected})
		if !failed {
			done <- nil
		}
		waitUntil(t, s, "first attempt ended", func() bool { return calls.Load() == 1 && len(s.adbMirrors) == 0 })
		sess.phase = sshconn.PhaseConnecting
		s.apply(sess, sshconn.Status{Phase: sshconn.PhaseConnected})
		if failed {
			waitUntil(t, s, "automatic retry", func() bool { return calls.Load() == 2 })
		} else if len(s.adbMirrors) != 0 {
			t.Fatal("reopened a manually closed mirror")
		}
		close(done)
	}
}

func TestADBMirrorPendingAcrossCatalogMerge(t *testing.T) {
	opts := testOptions(t)
	release := make(chan struct{})
	var calls, stops atomic.Int32
	opts.LaunchADBMirror = func(context.Context, string) (*adb.Mirror, error) {
		calls.Add(1)
		<-release
		return &adb.Mirror{Stop: func() { stops.Add(1) }}, nil
	}
	s := newTestState(t, opts)
	original := addStreamHost(s, Host{CatalogID: "zz", Protocol: protocolADB, Address: "phone", Label: "Phone"})
	openHost(s)
	s.launchADBMirror(original, true)
	waitUntil(t, s, "launch in progress", func() bool { return calls.Load() == 1 })
	saved := s.snapshot()
	duplicate := savedHostFromHost(original)
	duplicate.ID = "aa"
	saved.Hosts = append(saved.Hosts, duplicate)
	s.restoreShared(saved)
	merged := s.sessions[0].host
	if merged.CatalogID != duplicate.ID {
		t.Fatal("session did not adopt merged host")
	}
	s.launchADBMirror(merged, true)
	close(release)
	waitUntil(t, s, "original launch claimed", func() bool { return len(s.adbMirrors) == 1 && mirrorsSettled(s) })
	s.closeSession(s.sessions[0].ID)
	if calls.Load() != 1 || stops.Load() != 1 || len(s.adbMirrors) != 0 {
		t.Fatalf("launches=%d stops=%d mirrors=%d", calls.Load(), stops.Load(), len(s.adbMirrors))
	}
}
