# Tool login check at refresh Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Re-check the `gh` and `claude` logins on refresh (at most once a minute), hold new reviews while either is out, and show the problem in the status bar.

**Architecture:** `preflight` gains a login check for both tools, and Ghost's startup check uses it for Claude too. The engine keeps the latest login results, re-checks them off its loop when a poll arrives (throttled, one check at a time), and refuses to claim new reviews while any login fails, like the budget hold. `Snapshot` carries the results to the TUI status bar.

**Tech Stack:** Go, Bubble Tea TUI, existing engine test harness.

**Spec:** `docs/superpowers/specs/2026-12-05-tool-check-at-refresh-design.md`

## Global Constraints

- Login commands: `gh auth status` and `claude auth status --json` (reads `"loggedIn"`). Either a non-zero exit or `loggedIn: false` fails the check. Each command keeps the existing `checkTimeout` (10s).
- Fix text, without backticks: gh `run gh auth login`, claude `run claude auth login`.
- Throttle: `loginCheckEvery = time.Minute`, a constant in `internal/engine`.
- Wait reason for a held review: `<name> is not logged in (<fix>)`, e.g. `claude is not logged in (run claude auth login)`. It ranks after the manual pause and before the budget.
- Status-bar warning: `⚠ <name>: <detail> — <fix>`, e.g. `⚠ claude: not logged in — run claude auth login`.
- Log lines (engine logger, once per change): `Warn("reviews held: tool login failed", "tool", name, "detail", detail)` and `Info("reviews resumed: tool logins ok")`.
- The manual pause (`p`) and the login hold are independent; neither releases the other.
- Engine stress pair before committing engine work: `go test ./internal/engine/ -count=200 -timeout 60m` and `go test ./internal/engine/ -race -count=20 -timeout 60m`.
- Commits keep git hooks on and stage files by name; never stage `.beads/issues.jsonl`.

## Review Focus

- A `claude` CLI too old to have `auth status`: the check fails and reviews are held. Expected: the status bar shows Claude's own first line of output as the detail, so the cause is visible. Test in Task 1.
- A login command that hangs: it is cut off at 10s and counts as failed, and the engine's loop keeps handling polls meanwhile. Tests in Tasks 1 and 2.
- Pressing `R` repeatedly: no more than one login check a minute. Test in Task 2.
- Unpausing with `p` while a login is out: reviews stay held. Test in Task 2.
- Logging in again: the next check after the minute releases the hold and queued reviews start without another key. Test in Task 2.

---

### Task 1: Login checks in preflight

**Files:**
- Modify: `internal/preflight/preflight.go`
- Test: `internal/preflight/preflight_test.go`

**Interfaces:**
- Produces: `func Logins(ctx context.Context, run Runner) []Result`, results named `"gh"` then `"claude"`. `Run` keeps its three results (`git`, `gh`, `claude`), and its `claude` result now also fails on a failed Claude login, the same way `gh` already does.

- [ ] **Step 1: Write failing tests**
  - `TestLoginsOK`: the fake answers `claude auth status --json` with `{"loggedIn": true}` → two results, `gh` and `claude`, both OK.
  - `TestLoginsClaudeLoggedOut`: `{"loggedIn": false}` → claude `{OK: false, Detail: "not logged in", Fix: "run claude auth login"}`.
  - `TestLoginsClaudeCommandFails`: exit error with output `error: unknown command 'auth'` → not OK, `Detail == "error: unknown command 'auth'"`, `Fix == "run claude auth login"`.
  - `TestLoginsClaudeUnreadable`: output `not json` → not OK, `Detail == "could not read login status"`.
  - `TestLoginsGhFails`: `gh auth status` fails with output `token expired` → gh `{OK: false, Detail: "token expired", Fix: "run gh auth login"}`.
  - `TestLoginsTimeout`: the fake runner checks its context has a deadline no later than 10s away (the check must not hang forever).
  - `TestRunClaudeChecksLogin`: `Run` with `{"loggedIn": false}` → the `claude` result is not OK.
  The existing `fake` returns `name + " version 1.0"` for every command; extend it so a test can set a command's output as well as its error.
- [ ] **Step 2: Run** `go test ./internal/preflight/` — Expected: FAIL (`Logins` undefined).
- [ ] **Step 3: Implement `Logins`**, reusing the `gh auth status` logic from `gh()` (keep `gh()`'s own Fix text for the startup check unchanged) and adding a Claude login check that parses `loggedIn` with `encoding/json`. `Run`'s `claude` entry: the version check, then, if it passed, the login check.
- [ ] **Step 4: Run** `go test ./internal/preflight/ && go vet ./...` — Expected: PASS.
- [ ] **Step 5: Commit** `git add internal/preflight/preflight.go internal/preflight/preflight_test.go && git commit -m "Check the gh and claude logins (#29)"`

### Task 2: The engine re-checks logins and holds reviews

**Files:**
- Modify: `internal/engine/engine.go`, `cmd/ghost/main.go`
- Create: `internal/engine/logins.go`, `internal/engine/logins_test.go`

**Interfaces:**
- Consumes: `preflight.Logins`, `preflight.Result` (Task 1).
- Produces:
  - `Deps.CheckLogins func(ctx context.Context) []preflight.Result` (nil = never re-check) and `Deps.Logins []preflight.Result` (the startup results for `gh` and `claude`; checked at `Now()` when the engine is built).
  - `Snapshot.Logins []preflight.Result` (latest) and `Snapshot.LoginHeld bool`.

- [ ] **Step 1: Write failing tests** in `logins_test.go`, using the harness with a fake `CheckLogins` (counts calls; returns a settable result; optionally blocks on a channel) and the harness clock `h.now`:
  - `TestLoginFailureHoldsReviews`: start with both logins OK; set the fake to return claude `{OK: false, Detail: "not logged in", Fix: "run claude auth login"}`; advance the clock 61s; poll until `Snapshot().LoginHeld`. Then poll PR 2: it stays `queued` (no reviewer call), and `PRState("o/r", 2).Waiting == "claude is not logged in (run claude auth login)"`. The log holds `reviews held: tool login failed`.
  - `TestLoginRecoveryReleasesHold`: from the held state, the fake returns OK; advance 61s; poll until the queued review reaches `ready`. The log holds `reviews resumed: tool logins ok`, once.
  - `TestLoginCheckThrottled`: five polls within 59s of the start → `CheckLogins` not called; advance to 61s and poll twice → called exactly once.
  - `TestStartupLoginFailureHolds`: `Deps.Logins` has gh not OK → from the start a polled PR stays queued.
  - `TestUnpauseDoesNotReleaseLoginHold`: held, then `TogglePause()` twice → still `LoginHeld`, review still queued.
  - `TestSlowLoginCheckDoesNotBlockPolls`: the fake blocks until the test releases it; meanwhile a poll for PR 3 still gets PR 3 queued (and reviewed, since the last known logins are OK); release, and the engine stops cleanly at test end.
  - `TestRunningReviewFinishesWhenLoginFails`: a review that is running when a failing check lands still reaches `ready`.
- [ ] **Step 2: Run** `go test ./internal/engine/ -run Login` — Expected: FAIL (fields undefined).
- [ ] **Step 3: Implement.**
  - `logins.go`: engine state under `e.mu`: `logins []preflight.Result`, `loginsAt time.Time`; a separate `loginMu sync.Mutex` for "one check at a time" (TryLock, like `recheckMu`). `func (e *Engine) maybeCheckLogins(ctx context.Context)`: return if `CheckLogins` is nil, the last check is less than `loginCheckEvery` old, or a check is running; otherwise run it in a goroutine tracked by `e.wg` (respecting `e.stopping`, as other off-loop work does) and hand the results to `setLogins`. `func (e *Engine) setLogins(rs []preflight.Result)`: store them and the time; when the held state changes, write the log line, `poke()` on release; always `notify()`. `func (e *Engine) loginHold() (string, bool)` (caller holds `e.mu`): the first failing result's wait reason.
  - `New`: copy `Deps.Logins` and set `loginsAt = Now()`.
  - Run loop, `case r := <-e.polls:` call `e.maybeCheckLogins(ctx)`.
  - `claim`: return nil while `loginHold` holds (after the manual-pause check).
  - `waitReason`: the login reason after the pause and before the budget.
  - `Snapshot`: fill `Logins` and `LoginHeld`.
  - `cmd/ghost/main.go`: `CheckLogins: func(ctx context.Context) []preflight.Result { return preflight.Logins(ctx, d.runner) }`, and `Logins:` the startup `preflight.Run` results whose `Name` is `gh` or `claude` (run `preflight.Run` once and share it with `tui.Options.Checks`).
- [ ] **Step 4: Run** `go test ./... && go vet ./...`, then the engine stress pair — Expected: all PASS.
- [ ] **Step 5: Commit** `git commit -m "Hold reviews while a tool login is out (#29)"` (files by name).

### Task 3: Status bar shows the latest logins

**Files:**
- Modify: `internal/tui/model.go` (statusInfo assembly), `internal/tui/render.go` (`renderStatusBar`)
- Test: `internal/tui/render_test.go`, `internal/tui/engine_test.go`

**Interfaces:**
- Consumes: `Snapshot.Logins`, `Snapshot.LoginHeld` (Task 2).

- [ ] **Step 1: Write failing tests**
  - `TestStatusBarUsesLatestLogins`: startup checks `git ✓ gh ✓ claude ✓`; the snapshot's `Logins` has claude `{OK: false, Detail: "not logged in", Fix: "run claude auth login"}` → the bar shows `git ✓ gh ✓ claude ✗` and `⚠ claude: not logged in — run claude auth login`.
  - `TestStatusBarLoginsRecovered`: the snapshot's `Logins` all OK while the startup claude check failed → `claude ✓`, no warning.
  - The login warning comes after any `si.Err` (flash or poll error) and both can show.
- [ ] **Step 2: Run** `go test ./internal/tui/ -run StatusBar` — Expected: FAIL.
- [ ] **Step 3: Implement**: when building `statusInfo`, replace each startup check whose `Name` matches a snapshot login with that login result; `renderStatusBar` adds the warning for the first failing check that has a `Fix`.
- [ ] **Step 4: Run** `go test ./... && go vet ./...`, `gofmt -l internal cmd` prints nothing — Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "Show tool logins in the status bar as they change (#29)"` (files by name), then the beads export commit per bd memory `merge-beads-export`, push over HTTPS per `git-remote-https-when-remote`, open the PR.
