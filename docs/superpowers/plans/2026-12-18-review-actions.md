# Configurable Review Actions Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `disable_approve` and `disable_request_changes` lists of `org:`/`repo:` rules turn those review actions off per repo, enforced in the engine and mirrored in the TUI.

**Architecture:** `config.ActionRules` parses, validates and matches the rules. The engine exposes `DisabledAction(repo, event) string` and calls it at every gate: post event choice, explicit post event, auto-approve, `Approve`, `ApproveByHand`. The TUI asks the same method to filter the `P` prompt and to refuse `a`.

**Tech Stack:** Go, BurntSushi/toml, bubbletea v2.

**Spec:** `docs/superpowers/specs/2026-12-18-review-actions-design.md`

## Global Constraints

- Keys: `disable_approve`, `disable_request_changes` (top level, `[]string`, default empty).
- Rule forms: `org:NAME`, `repo:OWNER/NAME`; matching is case-insensitive.
- Validation error text: `disable_approve: "<entry>" must be "org:NAME" or "repo:OWNER/NAME"` (same shape for the other key).
- Reason texts, exactly:
  - `approving is disabled for <rule> (disable_approve)`
  - `requesting changes is disabled for <rule> (disable_request_changes)`
- Comment can never be disabled.
- Beads: ghost-s8m. Branch `issue-49-review-actions`. Never commit to main.
- Engine tests touching posting/approval: before claiming done, run `go test ./internal/engine -count=200` and `go test ./internal/engine -race -count=20` (repo memory).

## Review Focus

1. Mixed-case config vs GitHub names (`org:MyOrg` vs repo `myorg/api`): must match. (Task 1 `TestActionRulesMatch`.)
2. `org:my` must not match repo `myorg/api` (prefix confusion). (Task 1 `TestActionRulesMatch`.)
3. A review that reached post-unknown as REQUEST_CHANGES before the config changed: the retry keeps its first event, per spec. No new test; reviewer checks `post()` leaves that branch alone.
4. Thread-forced request changes (`enforceVerdict`) with Request Changes disabled: posts as a comment that includes the "Changes requested because…" note. (Task 2 `TestDisabledRequestChangesPostsComment` uses the harness's request_changes verdict and a VerdictNote.)
5. The `P` prompt's Enter default when the verdict maps to a disabled action: must be comment, never the disabled event. (Task 3 `TestPostPromptHidesDisabledActions`.)

---

### Task 1: Config rules

**Files:**
- Create: `internal/config/actions.go`, `internal/config/actions_test.go`
- Modify: `internal/config/config.go` (fields after `MaxPRsPerView`), `internal/config/validate.go` (call the check), `internal/config/default_config.toml` (commented example after `post_mode`), `README.md` (two rows in the config table after `post_mode`, plus a short "Review actions" subsection after "Footer and approval message")

**Interfaces:**
- Produces:
  - `type ActionRules []string`
  - `func (a ActionRules) Match(repo string) string`: the first entry matching `repo` ("owner/name"), as written in the config; `""` if none.
  - `func (a ActionRules) invalid() []string`: the entries that are not valid rules.
  - `Config.DisableApprove ActionRules \`toml:"disable_approve"\``, `Config.DisableRequestChanges ActionRules \`toml:"disable_request_changes"\``

- [ ] **Step 1: Write failing tests** in `actions_test.go`:

```go
func TestActionRulesMatch(t *testing.T)
// rules := ActionRules{"org:MyOrg", "repo:other/API"}
// Match("myorg/api") == "org:MyOrg"; Match("MYORG/x") == "org:MyOrg"
// Match("other/api") == "repo:other/API"; Match("other/web") == ""
// ActionRules{"org:my"}.Match("myorg/api") == ""; ActionRules(nil).Match("a/b") == ""
func TestActionRulesInvalid(t *testing.T)
// invalid of {"org:a","repo:a/b","a/b","org:","repo:a","repo:a/b/c","team:x","repo:/b"} == {"a/b","org:","repo:a","repo:a/b/c","team:x","repo:/b"}
func TestValidateRejectsBadActionRules(t *testing.T)
// Parse a config (use the existing helpers in validate_test.go) with disable_approve = ["myorg"]:
// Validate error contains `disable_approve: "myorg" must be "org:NAME" or "repo:OWNER/NAME"`.
// disable_request_changes = ["org:ok", "repo:x"] → error names "repo:x" and not "org:ok".
```

- [ ] **Step 2: Run** `go test ./internal/config/ -run 'ActionRules|BadActionRules'` → FAIL (undefined).
- [ ] **Step 3: Implement** `actions.go` and the fields, and add both checks to `Validate`.
- [ ] **Step 4: Docs:** add to `default_config.toml`:

```toml
# Review actions to switch off for some orgs or repos ("org:NAME" or
# "repo:OWNER/NAME"). Comment is always allowed; a disabled request-changes
# verdict posts as a comment instead.
# disable_request_changes = ["org:myorg"]
# disable_approve = ["repo:myorg/infra"]
```

README rows:

```markdown
| `disable_request_changes` | `[]` | Orgs/repos where Ghost never requests changes; see [Review actions](#review-actions) |
| `disable_approve` | `[]` | Orgs/repos where Ghost never approves; see [Review actions](#review-actions) |
```

- [ ] **Step 5: Run** `go test ./internal/config/` → PASS (the default-config parse test must still pass).
- [ ] **Step 6: Commit** `Add disable_approve and disable_request_changes rules (ghost-s8m)`.

---

### Task 2: Engine gates

**Files:**
- Create: `internal/engine/actions.go`, `internal/engine/actions_test.go`
- Modify: `internal/engine/post.go` (`PostPending`, `post`), `internal/engine/approve.go` (`blockedForApproval`, `ApproveByHand`)

**Interfaces:**
- Consumes: `config.ActionRules.Match`, `Config.DisableApprove`, `Config.DisableRequestChanges`.
- Produces: `func (e *Engine) DisabledAction(repo, event string) string`. It returns the exact reason text from Global Constraints for `github.EventApprove` / `github.EventRequestChanges` when a rule matches, and `""` otherwise (always `""` for COMMENT).

- [ ] **Step 1: Write failing tests** in `actions_test.go`, using `newHarness` (verdict request_changes, repo "o/r") and `approvingHarness`:

```go
func TestDisabledActionReasons(t *testing.T)
// cfg DisableApprove={"org:O"}, DisableRequestChanges={"repo:o/r"}:
// DisabledAction("o/r", APPROVE) == "approving is disabled for org:O (disable_approve)"
// DisabledAction("o/r", REQUEST_CHANGES) == "requesting changes is disabled for repo:o/r (disable_request_changes)"
// DisabledAction("o/r", COMMENT) == ""; DisabledAction("x/y", APPROVE) == ""
func TestDisabledRequestChangesPostsComment(t *testing.T)
// newHarness with DisableRequestChanges={"org:o"}; readyReview; then, as TestVerdictNoteOnlyForRequestChanges does:
// r, _ := h.st.LatestReview("o/r", 1); r.Summary, r.VerdictNote = "S", "N"; h.st.SaveReview(r)
// postPending(1) → post event "COMMENT"; body == "S\n\nN\n" + marker(r.ID);
// (an explicit COMMENT post still omits the note: TestVerdictNoteOnlyForRequestChanges stays green unchanged);
// outcome audit contains "posted as a comment: requesting changes is disabled for org:o (disable_request_changes)".
func TestExplicitDisabledEventRefused(t *testing.T)
// DisableRequestChanges={"org:o"}: PostPending(..., EventRequestChanges) errors with the reason; postCount()==0; review still Ready.
// DisableApprove={"org:o"}: PostPending(..., EventApprove) errors with the reason.
func TestDisabledApproveBlocksAutoApprove(t *testing.T)
// approvingHarness(RequireConfirm=false, DisableApprove={"repo:o/r"}); postedReview → approval state No, note == approve reason; no approval call made.
func TestApproveByHandRefusedWhenDisabled(t *testing.T)
// DisableApprove={"org:o"}: ApproveByHand errors with the reason, no approval call.
```

- [ ] **Step 2: Run** `go test ./internal/engine/ -run 'Disabled|ApproveByHandRefused'` → FAIL.
- [ ] **Step 3: Implement:**
  - `DisabledAction` in `actions.go`.
  - `PostPending`: after the event switch, if `event != ""` and `DisabledAction` is not empty, return `errors.New(reason)` before claiming.
  - `post`: in the `case event == ""` branch, after `eventFor`, if the event is REQUEST_CHANGES and disabled → event = COMMENT, and keep the reason in a local `downgradedFor`. Body: append `r.VerdictNote` when `event == RequestChanges || downgradedFor != ""`. Outcome `msg`: append `"; posted as a comment: " + downgradedFor`.
  - `blockedForApproval`: first line, `if why := e.DisabledAction(r.Repo, github.EventApprove); why != "" { return why }`. This covers `evaluateApproval`, `approve` and `ApprovalBlockers`.
  - `ApproveByHand`: the same check before `GetPR`.
- [ ] **Step 4: Run** `go test ./internal/engine/` → PASS. Then run the stress pair from Global Constraints → PASS.
- [ ] **Step 5: Commit** `Gate approve and request changes by repo in the engine (ghost-s8m)`.

---

### Task 3: TUI mirrors the gates

**Files:**
- Modify: `internal/tui/model.go` (`Engine` interface, `postChoice`, the `P` key, `handlePostKey`, `statusErr` prompt text, the `a` key)
- Modify: `internal/tui/engine_test.go` (`fakeEngine.disabled map[string]string` keyed by event, plus a `DisabledAction` method)
- Test: `internal/tui/post_prompt_test.go`

**Interfaces:**
- Consumes: `DisabledAction(repo, event string) string`, added to the TUI `Engine` interface.
- Produces: `postChoice` gains `disabled map[string]string` (event → reason).

- [ ] **Step 1: Write failing tests** in `post_prompt_test.go` (follow its existing setup for a ready review):

```go
func TestPostPromptHidesDisabledActions(t *testing.T)
// fake disabled[REQUEST_CHANGES]=reason; verdict request_changes; press P:
// status line contains "c comment" and "a approve", lacks "r request changes", and says "(enter: comment)".
// press enter → postEvents == ["COMMENT"].
func TestPostPromptDisabledKeyShowsReason(t *testing.T)
// disabled[APPROVE]=reason; P then a → no ApprovalBlockers/PostPending call; flash shows reason.
func TestApproveKeyRefusedWhenDisabled(t *testing.T)
// disabled[APPROVE]=reason; press a → no confirm prompt, no Approve/ApproveByHand call; flash shows reason.
```

- [ ] **Step 2: Run** `go test ./internal/tui/ -run 'PostPrompt|ApproveKeyRefused'` → FAIL.
- [ ] **Step 3: Implement:**
  - `P` fills `disabled` from `DisabledAction` for APPROVE and REQUEST_CHANGES. If `def` is disabled, `def = EventComment`.
  - The prompt text builds its options from the allowed actions.
  - `handlePostKey`: a key whose event is disabled sets `m.flash = reason` and returns.
  - `a`: if `DisabledAction(pr.Repo, EventApprove)` is not empty, set the flash to the reason and return.
- [ ] **Step 4: Run** `go test ./... && go vet ./...` → PASS.
- [ ] **Step 5: Commit** `Hide and refuse disabled review actions in the TUI (ghost-s8m, #49)`.
