# Check tool logins at refresh (issue #29)

## Intent

Ghost runs `gh` and `claude` on the user's behalf. When either login expires, reviews fail with an error after the fact. Today the tools are checked once, at startup (`internal/preflight`). `gh` gets `gh auth status`, and `claude` gets only `claude --version`, so a logged-out Claude still shows ✓ in the status bar.

The user wants Ghost to notice an expired login during refresh and hold new reviews until it is fixed, instead of letting them fail.

## Goals

- On each poll and on `R`, re-check `gh auth status` and `claude auth status`, at most once a minute.
- While a check fails, hold new reviews (they stay queued), as the daily budget does. Reviews already running finish.
- The status bar shows which tool is out, and how to fix it.
- The first passing check releases the hold, and queued reviews start without the user doing anything else.

## Non-goals

- Logging in for the user, or refreshing tokens.
- Changing the manual pause (`p`). The tool hold is separate: `p` doesn't release it, and it doesn't release `p`.
- Re-checking `git`, which has no login.

## Anti-goals

- A review that starts, and fails, while a check already shows the login is out.
- The hold staying on after the login is fixed, with no way out but a restart.
- Running `gh` and `claude` every 30 seconds on a short poll interval.
- A check that hangs and stops the engine's loop.

## Approaches

- **A. The engine checks and holds (picked).** The engine runs the checks off its loop when a poll arrives, throttled to once a minute. It keeps the latest results, and holds claiming new reviews while any check fails. `Snapshot` carries the results to the status bar.
- B. The TUI checks and calls the existing pause. This would mix the user's `p` with an automatic pause, and there would be no hold without the TUI open.
- C. Check only right before each review starts. Expired logins would only show once a review is due, and the status bar would stay stale.

## Design (decided with the user)

1. **What is checked.** `gh auth status` (as today), and `claude auth status --json`, which reads `"loggedIn"`. Either a non-zero exit or `loggedIn: false` fails the check. `claude --version` and `git --version` stay startup checks.
2. **When.** When a poll result reaches the engine, from the timer or from `R`, if the last check is at least one minute old. The check runs off the engine loop with the existing 10s timeout per command, and at most one check runs at a time. The startup results count as the first check.
3. **Hold.** While any login check fails, the engine claims no new reviews. A queued review's wait reason reads, for example, `claude is not logged in (run claude auth login)`. Running reviews are not touched.
4. **Release.** The first check where both pass releases the hold, and the engine looks for queued work straight away.
5. **Status bar.** It shows the latest results: `gh ✓ claude ✗`, plus a warning with the fix, such as `⚠ claude: not logged in — run claude auth login`.
6. **Audit and log.** When the hold starts and when it ends, Ghost writes one log line. It doesn't write a line for every check.

## Constraints

- Keep the engine's concurrency rules: work off the Run loop under a TryLock drops a trigger that arrives while it's busy, by design (see bd memory on engine concurrency tests).
- No new config keys. The minute throttle is a constant.

## Left to the builder

- Where the check function lives (`preflight` grows `Logins(ctx, run) []Result`, or similar) and how the engine receives it (a `Deps` field).
- The exact wording of the wait reason and the status-bar warning, keeping the tool name and the fix command.
- How a check result that arrives after shutdown has started is dropped.
