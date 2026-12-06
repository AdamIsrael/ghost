package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/AdamIsrael/ghost/internal/preflight"
)

// loginCheckEvery is the least time between login re-checks, however often
// polls arrive.
const loginCheckEvery = time.Minute

// maybeCheckLogins re-checks the tool logins off the Run loop when the last
// check is old enough. If a check is still running, it skips: a later poll
// tries again.
func (e *Engine) maybeCheckLogins(ctx context.Context) {
	if e.d.CheckLogins == nil {
		return
	}
	e.mu.Lock()
	due := e.d.Now().Sub(e.loginsAt) >= loginCheckEvery
	stopping := e.stopping
	e.mu.Unlock()
	if !due || stopping || !e.loginMu.TryLock() {
		return
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		defer e.loginMu.Unlock()
		rs := e.d.CheckLogins(ctx)
		if ctx.Err() != nil {
			return // shutdown killed the commands: their failure says nothing about the logins
		}
		e.setLogins(rs)
	}()
}

// setLogins records the latest login results. When reviews become held or
// released it logs once, and on release it looks for queued work.
func (e *Engine) setLogins(rs []preflight.Result) {
	e.mu.Lock()
	_, wasHeld := e.loginHold()
	e.logins, e.loginsAt = rs, e.d.Now()
	reason, held := e.loginHold()
	var down preflight.Result
	for _, r := range rs {
		if !r.OK {
			down = r
			break
		}
	}
	e.mu.Unlock()
	switch {
	case held && !wasHeld:
		e.d.Log.Warn("reviews held: tool login failed", "tool", down.Name, "detail", down.Detail, "reason", reason)
	case !held && wasHeld:
		e.d.Log.Info("reviews resumed: tool logins ok")
		e.poke()
	}
	e.notify()
}

// loginHold reports why new reviews are held by a failed login, if they
// are. The caller holds e.mu.
func (e *Engine) loginHold() (string, bool) {
	for _, r := range e.logins {
		if !r.OK {
			what := "is not logged in"
			if r.Detail == preflight.NotFound {
				what = "is not found on PATH"
			}
			return fmt.Sprintf("%s %s (%s)", r.Name, what, r.Fix), true
		}
	}
	return "", false
}

// loginHeldReason is loginHold's reason, "" when nothing is held. The caller
// holds e.mu.
func (e *Engine) loginHeldReason() string {
	reason, _ := e.loginHold()
	return reason
}
