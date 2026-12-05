# Post-time Comment / Request changes / Approve Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** When posting a held review with `P`, the user picks comment, request changes or approve, and the review posts once as that type with Ghost's body and inline comments.

**Architecture:** The store remembers the chosen event (`post_event`) and keeps the #13 verdict note apart from the summary (`verdict_note`). The engine's `post` takes the event, appends the note only for request changes, and records a posted approval as approved so auto-approve leaves it alone. A new `ApprovalBlockers` reuses the auto-approve check to produce the warning. The TUI turns `P` into a three-way prompt, plus a y/n step when approving over the rules.

**Tech Stack:** Go, SQLite (`internal/store` append-only migrations), Bubble Tea TUI, existing engine test harness.

**Spec:** `docs/superpowers/specs/2026-12-05-post-review-choice-design.md`

## Global Constraints

- Event strings: `github.EventComment = "COMMENT"`, `github.EventRequestChanges = "REQUEST_CHANGES"`, `github.EventApprove = "APPROVE"` (new consts in `internal/github/post.go`; replace the literals in `internal/github/post.go` and `internal/engine/post.go`).
- Approval note when posted as an approval: `approved by you when posting`; on the found-on-GitHub path: `approved by you when posting (found on GitHub from the earlier attempt)`.
- Own-PR downgrade of an approve, outcome text: `posted as a comment: GitHub refused the approval (it doesn't allow approving your own pull request)`. The review is not recorded as approved.
- Prompt copy: `Post <repo>#<n> as: c comment · r request changes · a approve (enter: <default>) · esc cancel`. `<default>` is `comment`, `request changes` or `approve`.
- Warning copy: `⚠ <reason> · <reason> — approve <repo>#<n> anyway? y/n`.
- Reviews posted by Ghost itself (`engine.go:443`, not held) keep today's choice: `REQUEST_CHANGES` for verdict `request_changes`, otherwise `COMMENT`.
- Retrying a `post-unknown` review always uses the stored `post_event`: it may already be on GitHub.
- Engine stress pair before committing engine tasks: `go test ./internal/engine/ -count=200 -timeout 60m` and `go test ./internal/engine/ -race -count=20 -timeout 60m`.
- Commits keep git hooks on and stage files by name; never stage `.beads/issues.jsonl`.

## Review Focus

- A `post-unknown` retry after the user picked approve: it must post (or find) the approval, never a comment, and must record it as approved. Test in Task 2.
- Approve on your own PR: posted as a comment, not recorded as approved, auto-approve still evaluated. Test in Task 2.
- A review saved before this change (note still inside `Summary`, `VerdictNote` empty) posts its summary unchanged. Test in Task 2.
- Head moved since the review: `ApprovalBlockers` lists `superseded: PR head moved to <sha7>`, and approving anyway still posts on the reviewed commit. Test in Task 3.
- `esc` or any other key in either prompt posts nothing. Test in Task 4.

---

### Task 1: Store the chosen event and the verdict note

**Files:**
- Modify: `internal/store/store.go` (migration 7), `internal/store/reviews.go` (`Review` fields, select/insert/update)
- Test: `internal/store/reviews_test.go`, `internal/store/store_test.go`

**Interfaces:**
- Produces: `store.Review.PostEvent string` (`""` until posted), `store.Review.VerdictNote string`.

- [ ] **Step 1: Write failing tests.** `TestReviewPostEventAndVerdictNoteRoundTrip`: save a review with `PostEvent: "APPROVE"`, `VerdictNote: "Changes requested because 1 open thread is still unresolved: a.go:3."`, reload with `LatestReview`, both equal. Extend the existing migration test so a v6 database migrates to v7 and old rows read `PostEvent == ""`, `VerdictNote == ""`.
- [ ] **Step 2: Run** `go test ./internal/store/` — Expected: FAIL (unknown fields).
- [ ] **Step 3: Implement.** Append migration 7: `ALTER TABLE reviews ADD COLUMN post_event TEXT NOT NULL DEFAULT ''; ALTER TABLE reviews ADD COLUMN verdict_note TEXT NOT NULL DEFAULT '';` (two statements in one migration entry, following the existing multi-statement entry at `store.go:67`). Read and write both columns wherever `threads` is.
- [ ] **Step 4: Run** `go test ./internal/store/ && go vet ./...` — Expected: PASS.
- [ ] **Step 5: Commit** `git add internal/store/store.go internal/store/reviews.go internal/store/reviews_test.go internal/store/store_test.go && git commit -m "Store a review's post event and verdict note (#36)"`

### Task 2: Engine posts with the chosen event

**Files:**
- Modify: `internal/github/post.go` (event consts), `internal/engine/engine.go` (note into `VerdictNote`; the not-held auto-post call), `internal/engine/post.go`, `internal/tui/model.go` (the `Engine` interface and the `P` call site, compile-only: pass `""` and drop the outcome)
- Test: `internal/engine/post_test.go`, `internal/engine/threads_test.go` (the review run now stores the note apart), `internal/tui/engine_test.go` (fake's signature)

**Interfaces:**
- Consumes: `Review.PostEvent`, `Review.VerdictNote` (Task 1).
- Produces:
  - `func (e *Engine) PostPending(ctx context.Context, repo string, number int, event string) (string, error)`. `event` is `""` (from the verdict) or one of the three `github.Event*` consts; anything else returns `unknown review type "<event>"`. The string is the outcome line that was audited (for example `APPROVE with 2 inline comments`).
  - `func (e *Engine) post(ctx context.Context, r *store.Review, event string) (string, error)`.
  - `func eventFor(verdict string) string`: `REQUEST_CHANGES` for `request_changes`, else `COMMENT`. Used for `""` and by Task 4 for the default.

- [ ] **Step 1: Write failing tests** in `post_test.go`, using the existing `PostPending` harness patterns:
  - `TestPostAsApprove`: an `approve` verdict posted with `EventApprove` sends one review with `Event == "APPROVE"`, with the body and inline comments; the review's `Approval == store.ApprovalApproved` and `ApprovalNote == "approved by you when posting"`; the fake `Approve` is never called, including after a poll recheck.
  - `TestPostAsCommentAndRequestChanges`: a `request_changes` verdict posted with `EventComment` sends `COMMENT`; an `approve` verdict posted with `EventRequestChanges` sends `REQUEST_CHANGES`. `Verdict` is unchanged in the store.
  - `TestPostDefaultEventFromVerdict`: `""` keeps today's mapping.
  - `TestPostUnknownEventRejected`: `"MERGE"` → error `unknown review type "MERGE"`, nothing posted, state still `ready`.
  - `TestPostApproveRetryUsesStoredEvent`: the first approve post fails with a 5xx (state `post-unknown`, `PostEvent == "APPROVE"`); `PostPending(..., "")` with `HasReview` returning true → approval recorded with note `approved by you when posting (found on GitHub from the earlier attempt)`; with `HasReview` false → posts `APPROVE`.
  - `TestPostApproveOwnPRDowngraded`: the fake post reports `Downgraded` → outcome contains `posted as a comment: GitHub refused the approval (it doesn't allow approving your own pull request)`; `Approval` is not `approved`; auto-approve evaluation runs as for a comment.
  - `TestVerdictNoteOnlyForRequestChanges`: a review with `Summary "S"`, `VerdictNote "N"` posts body starting `S\n\nN` with `EventRequestChanges` and without `N` for `EventApprove` and `EventComment`. A pre-change review (`Summary "S\n\nN"`, `VerdictNote ""`) posts `S\n\nN` for every event.
  - Update the #13 review-run test that asserts the note in `Summary`: the note is now in `VerdictNote` and `Summary` is the agent's summary.
- [ ] **Step 2: Run** `go test ./internal/engine/ -run 'TestPost|TestVerdictNote|TestReview'` — Expected: FAIL (signature / fields).
- [ ] **Step 3: Implement.**
  - Review run (`engine.go` ~419): `r.Summary = res.Summary`, `r.VerdictNote = note`. Keep the "verdict changed" audit.
  - `post`: resolve the event (stored `PostEvent` when `from == PostUnknown`; else the argument, `""` → `eventFor(r.Verdict)`), set `r.PostEvent` and save it together with the `posting` claim before sending. Append `"\n\n" + VerdictNote` to the body only for `REQUEST_CHANGES` and a non-empty note.
  - After a post or a found-on-GitHub: when the event is `APPROVE` and the review was not downgraded, call `setApproval(r, r.Approval, store.ApprovalApproved, <note>)` and skip `evaluateApproval`; otherwise call `evaluateApproval` as today. `postReplies` runs in every posted path, as today.
  - The not-held auto-post at `engine.go:443` calls `post(ctx, r, "")`.
- [ ] **Step 4: Run** `go test ./... && go vet ./...`, then the engine stress pair — Expected: all PASS.
- [ ] **Step 5: Commit** the changed files by name: `git commit -m "Post a review as the type the user picks (#36)"`

### Task 3: What would hold an approval

**Files:**
- Modify: `internal/engine/approve.go`, `internal/tui/model.go` (interface), `internal/tui/engine_test.go` (fake)
- Test: `internal/engine/approve_test.go`

**Interfaces:**
- Produces: `func (e *Engine) ApprovalBlockers(ctx context.Context, repo string, number int) ([]string, error)`: the reasons the latest review wouldn't be auto-approved now, `nil` when nothing holds it. Error `no review is waiting to be posted` when the latest review isn't `ready` or `post-unknown`.

- [ ] **Step 1: Write failing tests** `TestApprovalBlockers`, a table over the harness:
  - CI pending → contains the same reason text `decide` gives for pending CI.
  - One unrated, unresolved, not-own-nit thread → contains `1 unresolved blocking threads` (the #13 policy text).
  - Head moved (`GetPR` returns another head) → `superseded: PR head moved to <sha7>`.
  - All clear → `nil`.
  - It applies the rules even with `[auto_approve] enabled = false`.
  - `GetPR` error → returned as the error.
- [ ] **Step 2: Run** `go test ./internal/engine/ -run TestApprovalBlockers` — Expected: FAIL.
- [ ] **Step 3: Implement** from the pieces `evaluateApproval` uses: `GetPR`, the head check, `blockedForApproval(r)`, then `decide(r, pr).Reasons` when not eligible. No state change, no audit.
- [ ] **Step 4: Run** `go test ./... && go vet ./...` — Expected: PASS. (Read-only: no stress pair needed.)
- [ ] **Step 5: Commit** `git commit -m "Report what would hold an approval (#36)"` (files by name).

### Task 4: The post prompt in the TUI

**Files:**
- Modify: `internal/tui/model.go`, `internal/tui/render.go` (show `VerdictNote` in the review block when set)
- Test: `internal/tui/model_test.go` (or the file holding the `confirmApprove` tests), `internal/tui/render_test.go`

**Interfaces:**
- Consumes: `PostPending(ctx, repo, n, event) (string, error)` (Task 2), `ApprovalBlockers` (Task 3), `eventFor` behaviour via the review's `Verdict`.

- [ ] **Step 1: Write failing tests** with the fake engine:
  - `P` on a PR whose latest review is `ready` with verdict `approve` shows `Post o/r#1 as: c comment · r request changes · a approve (enter: approve) · esc cancel` and posts nothing yet.
  - `c` → `PostPending(..., "COMMENT")`; `r` → `"REQUEST_CHANGES"`; `enter` → the default's event.
  - `esc`, and an unrelated key such as `x` → nothing posted, prompt gone.
  - `a` with blockers `["CI pending", "1 unresolved blocking threads"]` → status `⚠ CI pending · 1 unresolved blocking threads — approve o/r#1 anyway? y/n`; `y` → `PostPending(..., "APPROVE")`; `n` → nothing.
  - `a` with no blockers → `PostPending(..., "APPROVE")` without the second prompt.
  - `a` when `ApprovalBlockers` errors → flash shows the error, nothing posted.
  - `P` when the latest review is `post-unknown` → `PostPending(..., "")` straight away (no prompt).
  - The done flash includes the outcome string, e.g. `posted o/r#1: APPROVE with 2 inline comments`.
  - Render: a review with `VerdictNote` shows the note line in the detail pane.
- [ ] **Step 2: Run** `go test ./internal/tui/` — Expected: FAIL.
- [ ] **Step 3: Implement** two prompt states beside `confirmApprove` (post choice; approve-anyway with its reasons), handled in the same key switch and shown through `statusErr`, following `handleApproveKey`. Blockers are fetched in a `tea.Cmd` that returns a message, so the UI never blocks.
- [ ] **Step 4: Run** `go test ./... && go vet ./...`, `gofmt -l internal cmd` prints nothing — Expected: PASS.
- [ ] **Step 5: Commit** `git commit -m "Choose comment, request changes or approve when posting (#36)"` (files by name), then the beads export commit per bd memory `merge-beads-export`, push over HTTPS per `git-remote-https-when-remote`, open the PR.
