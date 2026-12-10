# TUI Pane Focus and Detail Scrolling Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Left/right arrows move focus between the PR list and the details pane; up/down/PgUp/PgDn scroll the details pane when it has focus; tab/shift+tab alone switch views.

**Architecture:** Split `renderDetail` into a pure line builder (`detailLines`) and a windowing step that takes a scroll offset and draws a "↓ N more" indicator. `Model` gains a focus field and a detail scroll offset; `handleKey` routes keys by focus and clamps scroll using the same line builder the renderer uses.

**Tech Stack:** Go, charm.land/bubbletea/v2, lipgloss/v2.

**Spec:** `docs/superpowers/specs/2026-12-10-tui-pane-focus-design.md`

## Global Constraints

- `tab` / `shift+tab` are the only view-switching keys. `←/→/h/l` no longer switch views.
- `→`/`l` focus details; `←`/`h` focus the list.
- `↑↓`/`jk` move the PR cursor (list focus) or scroll 1 line (details focus).
- `pgup`/`pgdown` move the cursor one page (list focus) or scroll one page (details focus).
- Scroll clamps at top and bottom; resets to 0 when the selected PR or view changes.
- When the details pane is hidden (`detailWidth() < minDetailWidth`), focus behaves as list.
- No mouse support in this plan (tracked as ghost-edm).
- Beads issue: ghost-1z7. Branch: `issue-46-pane-focus`. Never commit to main.

## Review Focus

1. Terminal resized narrow while details is focused → `j/k` must move the PR cursor, not a hidden scroll. (Task 2 test `TestNarrowTerminalIgnoresDetailFocus`.)
2. Poll result changes the selected PR's content (shorter body) while scrolled → render must clamp, never show a blank pane. (Task 1 test `TestRenderDetailClampsScroll`.)
3. Pressing `j` many times at the bottom then `k` once → must move up immediately (no dead presses). (Task 2 test `TestDetailScrollClampsAtBottom`.)
4. Details content that fits the pane → no indicator and scroll keys are no-ops. (Task 1 `TestRenderDetailNoIndicatorWhenFits`, Task 2 `TestDetailScrollNoopWhenFits`.)
5. Forms and y/n prompts still get their keys first while details is focused (existing routing in `update` precedes `handleKey`; no new test, reviewer checks the routing order is unchanged).

---

### Task 1: Scrollable detail rendering

**Files:**
- Modify: `internal/tui/render.go:188-245` (`renderDetail`)
- Modify: `internal/tui/model.go:642` (only caller; pass `0` for now so it compiles)
- Modify: `internal/tui/render_test.go:209-215` (`renderDetailNow` helper passes scroll `0`)
- Test: `internal/tui/polish_test.go` (replace `TestLongBodyShowsMoreMarker`)

**Interfaces:**
- Produces:
  - `func (sty styles) detailLines(pr *github.PR, rs engine.PRState, desc []prbody.Line, ready bool, logPath string, now time.Time, width int) []string` — every line of the pane, untruncated. `pr == nil` returns the single muted "No pull request selected" line.
  - `func maxDetailScroll(total, height int) int` — `0` if `total <= height`, else `total - height`.
  - `func (sty styles) renderDetail(pr *github.PR, rs engine.PRState, desc []prbody.Line, ready bool, logPath string, now time.Time, scroll, width, height int) string` — clamps `scroll` to `[0, maxDetailScroll]`; draws `ls[scroll:]`. If lines remain below the window, the last row is `sty.muted.Render(fmt.Sprintf("↓ %d more", hidden))` where `hidden = total - (scroll + height - 1)`. Always returns exactly `height` lines via `block`.

- [ ] **Step 1: Write the failing tests** in `internal/tui/polish_test.go`, replacing `TestLongBodyShowsMoreMarker`. Build the 50-line body exactly as the old test does; use `testStyles.renderDetail(&pr, engine.PRState{}, prbody.Render(clean(pr.Body), 80), true, "", testNow, scroll, 80, 20)`.

```go
func TestRenderDetailScrollIndicator(t *testing.T)
// scroll=0: output has 20 lines; last line contains "↓ " and " more"; does NOT contain "o opens the PR".
// scroll=5: first line is no longer the "o/r#1" heading; "line 0" absent.

func TestRenderDetailClampsScroll(t *testing.T)
// scroll=10000: 20 lines; no "↓" indicator; last body line "line 49" present.
// scroll=-3: identical to scroll=0.

func TestRenderDetailNoIndicatorWhenFits(t *testing.T)
// pr.Body = "short", scroll=0 and scroll=7: no "↓"; output identical for both.

func TestMaxDetailScroll(t *testing.T)
// maxDetailScroll(10, 20)==0; (20,20)==0; (50,20)==30.
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/tui/ -run 'RenderDetail|MaxDetailScroll'`
Expected: FAIL to compile (`too many arguments` / `undefined: maxDetailScroll`).

- [ ] **Step 3: Implement** `detailLines`, `maxDetailScroll`, new `renderDetail` in `internal/tui/render.go`. Move the existing line-building body into `detailLines` minus the `room`/`hidden` truncation block. Update `renderDetailNow` and `model.go:642` to pass `0`.

- [ ] **Step 4: Run the package tests**

Run: `go test ./internal/tui/`
Expected: PASS (all existing tests included).

- [ ] **Step 5: Commit**

```bash
git add internal/tui/render.go internal/tui/model.go internal/tui/render_test.go internal/tui/polish_test.go
git commit -m "Render the detail pane as a scrollable window (ghost-1z7)"
```

---

### Task 2: Focus and key routing

**Files:**
- Modify: `internal/tui/model.go` (`Model` struct ~line 66, `handleKey` ~line 381, `render` ~line 598)
- Modify: `internal/tui/render.go:100` (help text)
- Modify: `README.md:80-84` (Keys table)
- Modify tests that use `l` to switch views: `internal/tui/polish_test.go:89`, `internal/tui/views_test.go:70`, `internal/tui/views_test.go:95` → use `tab`
- Modify: `internal/tui/model_test.go` (`key()` helper, `TestSwitchViews`)
- Test: `internal/tui/model_test.go`

**Interfaces:**
- Consumes: `detailLines`, `maxDetailScroll`, `renderDetail(..., scroll, width, height)` from Task 1.
- Produces (internal to `model.go`):
  - `type pane int` with `const ( paneList pane = iota; paneDetail )`
  - `Model` fields `focus pane`, `detailScroll int`
  - `func (m Model) detailFocused() bool` — `m.focus == paneDetail && m.detailWidth() >= minDetailWidth`
  - `func (m Model) detailContent() []string` — calls `detailLines` with the same arguments `render` uses today (selected PR, `m.prState`, cached body for `detailWidth()`, `m.opts.LogPath`, `time.Now()`, `detailWidth()`); `render` uses it too so the two never disagree.
  - `func (m *Model) scrollDetail(delta int)` — `m.detailScroll = clamp(m.detailScroll+delta, 0, maxDetailScroll(len(m.detailContent()), m.height-2))`

- [ ] **Step 1: Write the failing tests** in `internal/tui/model_test.go`. Extend `key()` with `"tab"` → `{Code: tea.KeyTab}`, `"shift+tab"` → `{Code: tea.KeyTab, Mod: tea.ModShift}`, `"up"`/`"down"` → `KeyUp`/`KeyDown`, `"pgup"`/`"pgdown"` → `KeyPgUp`/`KeyPgDown`. Use a PR whose body is 50 paragraphs (`"line 0"`..`"line 49"`), window 120×20.

```go
func TestSwitchViews(t *testing.T)            // rewrite: tab → Mine, tab → wraps to Team, shift+tab → Mine. Also: right does NOT change view ("First PR" still shown).
func TestRightFocusesDetailAndScrolls(t *testing.T)
// right, then j ×5: screen no longer contains "o/r#1  First PR" heading in the detail pane; list selection unchanged (still PR 1).
// left, then j: cursor moves to PR 2 (screen contains "o/r#2").
func TestDetailPageKeys(t *testing.T)
// right, pgdown: "line 0" gone; pgup: heading back.
func TestDetailScrollClampsAtBottom(t *testing.T)
// right, j ×500, then k ×1: "↓ 1 more" shown (one press moved off the bottom).
func TestDetailScrollResetsOnSelectionChange(t *testing.T)
// right, j ×5, left, j, right: detail heading "o/r#2" visible at top.
// right, j ×5, tab, shift+tab: heading visible again (view change resets).
func TestDetailScrollNoopWhenFits(t *testing.T)
// short body; right, j ×3: screen identical to before the j presses.
func TestNarrowTerminalIgnoresDetailFocus(t *testing.T)
// width 120: right; then WindowSizeMsg width 40; j moves cursor to PR 2.
func TestListPageKeys(t *testing.T)
// 30 PRs, height 12; pgdown moves selection to PR 11 (cursor 0 + bodyH 10); pgup back to PR 1; pgdown at end clamps to last PR.
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/tui/ -run 'SwitchViews|Detail|ListPageKeys|NarrowTerminalIgnores'`
Expected: FAIL (right still switches views; no scrolling).

- [ ] **Step 3: Implement routing in `handleKey`**
  - `"tab"` / `"shift+tab"`: switch view (existing code), set `cursor`, `detailScroll` to 0.
  - `"right", "l"`: if `m.detailWidth() >= minDetailWidth` set `focus = paneDetail`.
  - `"left", "h"`: `focus = paneList`.
  - `"down","j"` / `"up","k"`: if `detailFocused()` → `scrollDetail(±1)`; else move cursor as today and set `detailScroll = 0` when it moved.
  - `"pgdown"` / `"pgup"`: if `detailFocused()` → `scrollDetail(±(m.height-3))` (body height minus the indicator row, min 1); else move cursor by `m.height-2`, clamped to `[0, len-1]`, reset `detailScroll`.
  - Also reset `detailScroll = 0` at the other cursor resets: `model.go:678`, `model.go:750`.
  - In `render`, pass `m.detailScroll` to `renderDetail`, and draw the separator with `m.sty.heading` instead of `m.sty.border` when `detailFocused()`.

- [ ] **Step 4: Update the three `key("l")` view switches** in `polish_test.go:89` and `views_test.go:70,95` to `key("tab")`; update help text at `render.go:100` to start `"tab switch view · ←/→ pane · "…`; update README Keys table:

```markdown
| `tab` / `shift+tab` | Switch view |
| `←` `→` / `h` `l` | Move focus between the PR list and the details pane |
| `↑` `↓` / `j` `k` | Move through PRs, or scroll the details pane when it has focus |
| `PgUp` `PgDn` | Move a page through PRs, or scroll the details pane a page |
```

- [ ] **Step 5: Run all tests and vet**

Run: `go test ./... && go vet ./...`
Expected: PASS, no vet output. (Repo memory: no engine/store concurrency touched, so no stress run needed.)

- [ ] **Step 6: Manual check**

Run `go run ./cmd/ghost`, select a PR with a long description, press `→`, `j`, `PgDn`, `←`, `j`. Expected: details scroll, divider highlights while focused, list cursor moves after `←`.

- [ ] **Step 7: Commit**

```bash
git add internal/tui/ README.md
git commit -m "Arrow keys switch panes; scroll PR details (ghost-1z7, #46)"
```
