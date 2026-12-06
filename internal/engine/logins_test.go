package engine

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AdamIsrael/ghost/internal/preflight"
	"github.com/AdamIsrael/ghost/internal/store"
)

var (
	loginsOK   = []preflight.Result{{Name: "gh", OK: true}, {Name: "claude", OK: true}}
	claudeOut  = []preflight.Result{{Name: "gh", OK: true}, {Name: "claude", Detail: "not logged in", Fix: "run claude auth login"}}
	claudeWait = "claude is not logged in (run claude auth login)"
)

// loginFake stands in for preflight.Logins: it counts calls, returns what
// the test sets, and blocks while block is set and open.
type loginFake struct {
	mu    sync.Mutex
	calls int
	res   []preflight.Result
	block chan struct{}
}

func (f *loginFake) check(context.Context) []preflight.Result {
	f.mu.Lock()
	f.calls++
	res, block := f.res, f.block
	f.mu.Unlock()
	if block != nil {
		<-block
	}
	return res
}

func (f *loginFake) set(rs []preflight.Result) { f.mu.Lock(); f.res = rs; f.mu.Unlock() }
func (f *loginFake) count() int                { f.mu.Lock(); defer f.mu.Unlock(); return f.calls }

// loginHarness builds the engine with startup login results and a fake
// re-check, on a fixed clock the test moves with h.advance.
func loginHarness(t *testing.T, startup []preflight.Result) (*harness, *loginFake) {
	t.Helper()
	h := newHarness(t, nil)
	f := &loginFake{res: loginsOK}
	h.mu.Lock()
	h.now = time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	h.mu.Unlock()
	d := h.e.d
	d.CheckLogins, d.Logins = f.check, startup
	h.e = New(h.e.cfg, d)
	return h, f
}

func (h *harness) loginHeld() bool { return h.e.Snapshot().LoginHeld }

// holdByClaude takes a running engine with good logins to the held state.
func holdByClaude(t *testing.T, h *harness, f *loginFake) {
	t.Helper()
	f.set(claudeOut)
	h.advance(61 * time.Second)
	h.pollUntil(t, "login hold", h.loginHeld, ghPR(1, "sha1"))
}

func TestLoginFailureHoldsReviews(t *testing.T) {
	h, f := loginHarness(t, loginsOK)
	h.start()
	holdByClaude(t, h, f)
	before := h.rev.count()
	h.poll("Team", ghPR(2, "sha2"))
	waitFor(t, "PR 2 queued", func() bool { return h.state(2) == store.Queued })
	if w := h.e.PRState("o/r", 2).Waiting; w != claudeWait {
		t.Errorf("waiting = %q, want %q", w, claudeWait)
	}
	time.Sleep(50 * time.Millisecond)
	if h.state(2) != store.Queued || h.rev.count() > before+1 {
		t.Errorf("review started while held: state %s, reviews %d→%d", h.state(2), before, h.rev.count())
	}
	waitFor(t, "hold logged", func() bool { return strings.Contains(h.log.String(), "reviews held: tool login failed") })
	if snap := h.e.Snapshot(); len(snap.Logins) != 2 || snap.Logins[1].OK {
		t.Errorf("snapshot logins = %+v", snap.Logins)
	}
}

func TestLoginRecoveryReleasesHold(t *testing.T) {
	h, f := loginHarness(t, loginsOK)
	h.start()
	holdByClaude(t, h, f)
	h.poll("Team", ghPR(2, "sha2"))
	waitFor(t, "PR 2 queued", func() bool { return h.state(2) == store.Queued })
	f.set(loginsOK)
	h.advance(61 * time.Second)
	h.pollUntil(t, "hold released", func() bool { return !h.loginHeld() }, ghPR(2, "sha2"))
	waitFor(t, "PR 2 reviewed", func() bool { return h.state(2) == store.Ready })
	if n := strings.Count(h.log.String(), "reviews resumed: tool logins ok"); n != 1 {
		t.Errorf("resumed logged %d times, want 1", n)
	}
}

func TestLoginCheckThrottled(t *testing.T) {
	h, f := loginHarness(t, loginsOK)
	h.start()
	for i := 0; i < 5; i++ {
		h.advance(10 * time.Second) // up to 50s: still inside the minute
		h.poll("Team", ghPR(1, "sha1"))
	}
	waitFor(t, "PR 1 reviewed", func() bool { return h.state(1) == store.Ready })
	if n := f.count(); n != 0 {
		t.Fatalf("checked %d times within the first minute", n)
	}
	h.advance(11 * time.Second) // 61s
	waitFor(t, "one check", func() bool { h.poll("Team", ghPR(1, "sha1")); return f.count() >= 1 })
	h.poll("Team", ghPR(1, "sha1"))
	h.poll("Team", ghPR(1, "sha1"))
	time.Sleep(50 * time.Millisecond)
	if n := f.count(); n != 1 {
		t.Errorf("checked %d times, want 1", n)
	}
}

func TestStartupLoginFailureHolds(t *testing.T) {
	h, _ := loginHarness(t, []preflight.Result{{Name: "gh", Detail: "token expired", Fix: "run gh auth login"}, {Name: "claude", OK: true}})
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	waitFor(t, "PR 1 queued", func() bool { return h.state(1) == store.Queued })
	if w := h.e.PRState("o/r", 1).Waiting; w != "gh is not logged in (run gh auth login)" {
		t.Errorf("waiting = %q", w)
	}
	if !h.loginHeld() {
		t.Error("not held at startup")
	}
}

func TestUnpauseDoesNotReleaseLoginHold(t *testing.T) {
	h, f := loginHarness(t, loginsOK)
	h.start()
	holdByClaude(t, h, f)
	h.e.TogglePause()
	h.e.TogglePause()
	h.poll("Team", ghPR(2, "sha2"))
	waitFor(t, "PR 2 queued", func() bool { return h.state(2) == store.Queued })
	time.Sleep(50 * time.Millisecond)
	if !h.loginHeld() || h.state(2) != store.Queued {
		t.Errorf("held %v, PR 2 %s", h.loginHeld(), h.state(2))
	}
}

func TestSlowLoginCheckDoesNotBlockPolls(t *testing.T) {
	h, f := loginHarness(t, loginsOK)
	block := make(chan struct{})
	defer close(block) // before the harness stops the engine
	f.mu.Lock()
	f.block = block
	f.mu.Unlock()
	h.start()
	h.advance(61 * time.Second)
	h.poll("Team", ghPR(1, "sha1"))
	waitFor(t, "check started", func() bool { return f.count() == 1 })
	h.poll("Team", ghPR(3, "sha3"))
	waitFor(t, "PR 3 reviewed while the check hangs", func() bool { return h.state(3) == store.Ready })
}

func TestRunningReviewFinishesWhenLoginFails(t *testing.T) {
	h, f := loginHarness(t, loginsOK)
	h.rev.release = make(chan struct{})
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	waitFor(t, "PR 1 running", func() bool { return h.state(1) == store.Running })
	holdByClaude(t, h, f)
	close(h.rev.release)
	waitFor(t, "PR 1 finished", func() bool { return h.state(1) == store.Ready })
}

func TestMissingToolWaitReason(t *testing.T) {
	h, _ := loginHarness(t, []preflight.Result{{Name: "gh", Detail: preflight.NotFound, Fix: "install gh: https://cli.github.com"}, {Name: "claude", OK: true}})
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	waitFor(t, "PR 1 queued", func() bool { return h.state(1) == store.Queued })
	if w, want := h.e.PRState("o/r", 1).Waiting, "gh is not found on PATH (install gh: https://cli.github.com)"; w != want {
		t.Errorf("waiting = %q, want %q", w, want)
	}
}

func TestLoginCheckCutByShutdownIsDropped(t *testing.T) {
	h, _ := loginHarness(t, loginsOK)
	started, returned := make(chan struct{}), make(chan struct{})
	h.e.d.CheckLogins = func(ctx context.Context) []preflight.Result {
		close(started)
		<-ctx.Done() // the real commands are killed by the cancelled context
		defer close(returned)
		return claudeOut
	}
	h.start()
	h.advance(61 * time.Second)
	h.poll("Team", ghPR(1, "sha1"))
	<-started
	h.cancel()
	<-returned
	time.Sleep(50 * time.Millisecond)
	if strings.Contains(h.log.String(), "reviews held") || h.loginHeld() {
		t.Errorf("shutdown counted as a failed login: held %v, log %q", h.loginHeld(), h.log.String())
	}
}
