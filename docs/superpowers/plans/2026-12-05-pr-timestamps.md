# PR Timestamps Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Show when a PR was opened and last updated in the TUI detail panel (GH #37).

**Architecture:** Fetch `createdAt` from GitHub alongside the existing `updatedAt`, carry it on `github.PR`, and render one muted line under the author line in `renderDetail` using a new `ago` helper. The render clock is passed in so tests are deterministic.

**Tech Stack:** Go, GitHub GraphQL, Bubble Tea / lipgloss.

**Spec:** `docs/superpowers/specs/2026-12-05-pr-timestamps-design.md`

## Global Constraints

- Line format: `Opened <ago> (<date>)   Updated <ago>` (three spaces between halves), muted style, directly under the `by @author +N −N  N files` line.
- `ago` buckets: `just now` (<1m), `5m ago`, `3h ago`, `12d ago`, `4mo ago`, `1y ago`.
- Zero timestamp omits its half; both zero omits the line.
- No changes to list rows.

## Review Focus

- Future timestamps (clock skew between GitHub and the local machine): expect `just now`, never `-3m ago`. Test in Task 2.
- PR opened in a previous year: date shows the year (`Nov 23, 2025`) so "Nov 23" isn't ambiguous. Test in Task 2.
- Zero `CreatedAt`/`UpdatedAt` (fixtures, demo model, old cached data): no stray `Opened  ()` text; README screenshots stay unchanged. Test in Task 2.
- Bucket boundaries (59s, 59m, 23h, 29d, 364d): each lands in the lower unit. Test in Task 2.
- Single-PR query (`prQuery`) gets `createdAt` too, not only the search query. Test in Task 1.

---

### Task 1: Fetch `createdAt` into `github.PR`

**Files:**
- Modify: `internal/github/github.go` (`PR` struct ~line 42, `searchQuery` ~115, `prNode` ~142, `toPR` ~262, `prQuery` ~297)
- Modify: `internal/github/testdata/search.json`, `internal/github/testdata/pr.json`
- Test: `internal/github/github_test.go`

**Interfaces:**
- Produces: `PR.CreatedAt time.Time` (next to `UpdatedAt`; zero = unknown).

- [ ] **Step 1: Write the failing tests.** In the existing search test's `want` (~line 67) add `CreatedAt: time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC)`. In the existing single-PR fetch test, assert `CreatedAt` equals the value placed in `pr.json` (use `2026-10-02T08:00:00Z`).
- [ ] **Step 2: Add fixture data.** `"createdAt": "2026-10-01T08:00:00Z"` to the first PR node in `search.json`; `"createdAt": "2026-10-02T08:00:00Z"` in `pr.json`.
- [ ] **Step 3: Run** `go test ./internal/github/` — Expected: FAIL (CreatedAt zero / unknown field).
- [ ] **Step 4: Implement.** Add `createdAt` after `isDraft` in both GraphQL strings, `CreatedAt time.Time \`json:"createdAt"\`` on `prNode`, `CreatedAt` on `PR`, and `CreatedAt: n.CreatedAt` in `toPR`.
- [ ] **Step 5: Run** `go test ./internal/github/` — Expected: PASS.

### Task 2: `ago` helper and the detail-panel line

**Files:**
- Modify: `internal/tui/render.go` (`renderDetail` ~line 190; new helpers next to `sinceMyReview`)
- Modify: `internal/tui/model.go:608` (pass `time.Now()`)
- Modify: `internal/tui/render_test.go:156` (`renderDetailNow` passes a fixed clock)
- Test: `internal/tui/render_test.go`

**Interfaces:**
- Consumes: `github.PR.CreatedAt`, `github.PR.UpdatedAt`.
- Produces:
  - `func ago(t, now time.Time) string`
  - `func prDates(pr github.PR, now time.Time) string` — the full line text, `""` when both are zero.
  - `renderDetail(pr *github.PR, rs engine.PRState, desc []prbody.Line, ready bool, logPath string, now time.Time, width, height int) string` (new `now` param before `width`).

- [ ] **Step 1: Write the failing tests** in `render_test.go`:

```go
func TestAgo(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		d    time.Duration
		want string
	}{
		{-5 * time.Minute, "just now"}, // future: clock skew
		{59 * time.Second, "just now"},
		{time.Minute, "1m ago"},
		{59 * time.Minute, "59m ago"},
		{time.Hour, "1h ago"},
		{23 * time.Hour, "23h ago"},
		{24 * time.Hour, "1d ago"},
		{29 * 24 * time.Hour, "29d ago"},
		{30 * 24 * time.Hour, "1mo ago"},
		{364 * 24 * time.Hour, "12mo ago"},
		{365 * 24 * time.Hour, "1y ago"},
	} {
		if got := ago(now.Add(-c.d), now); got != c.want {
			t.Errorf("ago(-%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

func TestPRDates(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	created := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
	updated := now.Add(-3 * time.Hour)
	for _, c := range []struct {
		pr   github.PR
		want string
	}{
		{github.PR{CreatedAt: created, UpdatedAt: updated}, "Opened 12d ago (Nov 23)   Updated 3h ago"},
		{github.PR{CreatedAt: created.AddDate(-1, 0, 0)}, "Opened 1y ago (Nov 23, 2025)"},
		{github.PR{UpdatedAt: updated}, "Updated 3h ago"},
		{github.PR{CreatedAt: created}, "Opened 12d ago (Nov 23)"},
		{github.PR{}, ""},
	} {
		if got := prDates(c.pr, now); got != c.want {
			t.Errorf("prDates(%v, %v) = %q, want %q", c.pr.CreatedAt, c.pr.UpdatedAt, got, c.want)
		}
	}
}
```

  Also extend `TestRenderDetail` (or add `TestRenderDetailShowsDates`): with `CreatedAt`/`UpdatedAt` set, the stripped output's line after the `by @…` line contains `Opened` and `Updated`; with both zero, output contains neither.
- [ ] **Step 2: Run** `go test ./internal/tui/ -run 'TestAgo|TestPRDates|TestRenderDetail'` — Expected: FAIL (undefined `ago`, `prDates`).
- [ ] **Step 3: Implement** `ago` (months = days/30, years = days/365; negative → `just now`), `prDates` (date layout `Jan 2`, or `Jan 2, 2006` when the year differs from `now`'s; compare in `now.Location()`), add the `now` param to `renderDetail`, and append `sty.muted.Render(cleanLine(line))` after the author line when non-empty. Update the call in `model.go:608` to pass `time.Now()` and `renderDetailNow` to pass a fixed `time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)`.
- [ ] **Step 4: Run** `go test ./...` and `go vet ./...` — Expected: PASS, no vet output.
- [ ] **Step 5: Manual check.** `go build ./... && ./ghost` (or the repo's usual run), select a PR, confirm the line appears under the author line.
