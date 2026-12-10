package tui

import (
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/AdamIsrael/ghost/internal/config"
	"github.com/AdamIsrael/ghost/internal/engine"
	"github.com/AdamIsrael/ghost/internal/github"
	"github.com/AdamIsrael/ghost/internal/prbody"
	"github.com/AdamIsrael/ghost/internal/preflight"
)

func samplePR(n int, title string) github.PR {
	return github.PR{
		Repo: "o/r", Number: n, Title: title, URL: "https://github.com/o/r/pull/1",
		Author: "octocat", Body: "Body text here.", BaseRef: "main", HeadRef: "feat",
		HeadSHA: "abc1234def", CIState: "SUCCESS", ReviewDecision: "REVIEW_REQUIRED",
		Additions: 10, Deletions: 2, ChangedFiles: 3,
	}
}

func lines(s string) []string { return strings.Split(ansi.Strip(s), "\n") }

func TestFitTruncatesAndPads(t *testing.T) {
	if got := fit("hello", 8); got != "hello   " {
		t.Errorf("pad: %q", got)
	}
	if got := fit("hello world", 6); lipgloss.Width(got) != 6 || !strings.HasSuffix(got, "…") {
		t.Errorf("truncate: %q", got)
	}
	if got := fit("x", 0); got != "" {
		t.Errorf("zero width: %q", got)
	}
}

func TestRenderFilterBar(t *testing.T) {
	views := []config.View{{Name: "Team"}, {Name: "Mine"}}
	out := ansi.Strip(testStyles.renderFilterBar(views, 1, map[string]int{"Team": 3}, nil, 80))
	if !strings.Contains(out, "Team (3)") || !strings.Contains(out, "Mine (…)") {
		t.Errorf("filter bar = %q", out)
	}
	if lipgloss.Width(out) != 80 {
		t.Errorf("width = %d", lipgloss.Width(out))
	}
}

func TestRenderListScrollsToCursor(t *testing.T) {
	prs := []github.PR{samplePR(1, "one"), samplePR(2, "two"), samplePR(3, "three"), samplePR(4, "four")}
	ls := lines(testStyles.renderList(prs, 3, 50, 2, "", true))
	if len(ls) != 2 || !strings.Contains(ls[0], "three") || !strings.Contains(ls[1], "four") {
		t.Errorf("list = %q", ls)
	}
	if !strings.Contains(ls[1], "o/r#4") || !strings.Contains(ls[1], "Ready") {
		t.Errorf("row missing repo/number/status: %q", ls[1])
	}
}

func TestRenderListEmpty(t *testing.T) {
	ls := lines(testStyles.renderList(nil, 0, 30, 3, "No pull requests", true))
	if len(ls) != 3 || !strings.Contains(ls[0], "No pull requests") {
		t.Errorf("empty list = %q", ls)
	}
}

func TestRenderDetail(t *testing.T) {
	pr := samplePR(42, "Add retries")
	out := ansi.Strip(renderDetailNow(testStyles, &pr, engine.PRState{}, 60, 20))
	for _, want := range []string{"o/r#42", "Add retries", "@octocat", "+10 −2", "3 files", "Ready", "passing", "review required", "feat → main", "abc1234", "Audit trail", "Body text here."} {
		if !strings.Contains(out, want) {
			t.Errorf("detail missing %q:\n%s", want, out)
		}
	}
	if n := len(lines(renderDetailNow(testStyles, &pr, engine.PRState{}, 60, 5))); n != 5 {
		t.Errorf("detail not clipped to height: %d lines", n)
	}
	if !strings.Contains(ansi.Strip(renderDetailNow(testStyles, nil, engine.PRState{}, 40, 3)), "No pull request selected") {
		t.Error("nil PR message missing")
	}
}

// testNow is the render clock in detail-pane tests.
var testNow = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

// #37: when the PR was opened and last updated.
func TestAgo(t *testing.T) {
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
		if got := ago(testNow.Add(-c.d), testNow); got != c.want {
			t.Errorf("ago(-%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

func TestPRDates(t *testing.T) {
	created := time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC)
	updated := testNow.Add(-3 * time.Hour)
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
		if got := prDates(c.pr, testNow); got != c.want {
			t.Errorf("prDates(%v, %v) = %q, want %q", c.pr.CreatedAt, c.pr.UpdatedAt, got, c.want)
		}
	}
}

func TestRenderDetailShowsDates(t *testing.T) {
	pr := samplePR(42, "Add retries")
	if out := ansi.Strip(renderDetailNow(testStyles, &pr, engine.PRState{}, 80, 20)); strings.Contains(out, "Opened") || strings.Contains(out, "Updated") {
		t.Errorf("zero dates should add no line:\n%s", out)
	}
	pr.CreatedAt, pr.UpdatedAt = time.Date(2026, 11, 23, 9, 0, 0, 0, time.UTC), testNow.Add(-3*time.Hour)
	ls := lines(ansi.Strip(renderDetailNow(testStyles, &pr, engine.PRState{}, 80, 20)))
	if len(ls) < 3 || !strings.Contains(ls[1], "@octocat") || !strings.Contains(ls[2], "Opened 12d ago (Nov 23)   Updated 3h ago") {
		t.Errorf("dates line not under the author line:\n%s", strings.Join(ls, "\n"))
	}
}

func TestRenderStatusBar(t *testing.T) {
	si := statusInfo{
		SpendUSD: 0, MaxDailyUSD: 10, LastPoll: time.Date(2026, 10, 9, 10, 4, 0, 0, time.Local),
		Checks: []preflight.Result{{Name: "gh", OK: true}, {Name: "claude", OK: false}},
		Err:    "Team: rate limited",
	}
	out := ansi.Strip(testStyles.renderStatusBar(si, 200))
	for _, want := range []string{"Spend today $0.00 / $10.00", "Last poll 10:04", "gh ✓", "claude ✗", "Team: rate limited"} {
		if !strings.Contains(out, want) {
			t.Errorf("status bar missing %q: %q", want, out)
		}
	}
	if !strings.Contains(ansi.Strip(testStyles.renderStatusBar(statusInfo{MaxDailyUSD: 10}, 100)), "Last poll —") {
		t.Error("zero LastPoll should render as —")
	}
}

func TestRenderDetailNormalizesCRLF(t *testing.T) {
	pr := samplePR(1, "t")
	pr.Body = "line one here\r\nline two"
	raw := renderDetailNow(testStyles, &pr, engine.PRState{}, 60, 20)
	if strings.Contains(raw, "\r") {
		t.Error("carriage return reached the terminal")
	}
	out := ansi.Strip(raw)
	if !strings.Contains(out, "line one here") || !strings.Contains(out, "line two") {
		t.Errorf("body lines missing:\n%s", out)
	}
}

func TestRenderStripsControlAndEscapeSequences(t *testing.T) {
	pr := samplePR(1, "evil\r✓ Approved \x1b[8mhidden\x07\x9b")
	pr.Body = "x\x1bP tmux;\x1b\x1b]52;c;ZXZpbA==\x07\x1b\\ y\tz"
	pr.Author = "bad\nactor"
	for name, raw := range map[string]string{
		"row":    testStyles.renderRow(pr, 80, false, true),
		"detail": renderDetailNow(testStyles, &pr, engine.PRState{}, 80, 20),
	} {
		if strings.ContainsAny(raw, "\r\x07") || strings.Contains(raw, "\x9b") || strings.Contains(raw, "\u009b") || strings.Contains(raw, "\x1b[8m") || strings.Contains(raw, "\x1bP") || strings.Contains(raw, "\x1b]52") {
			t.Errorf("%s: control or escape sequence reached the terminal: %q", name, raw)
		}
	}
	out := ansi.Strip(renderDetailNow(testStyles, &pr, engine.PRState{}, 80, 20))
	// A paragraph's whitespace collapses, as on GitHub, so the tab is a space.
	if !strings.Contains(out, "@bad actor") || !strings.Contains(out, "y z") || strings.Contains(out, "\t") {
		t.Errorf("single-line fields should fold newlines; no tabs should remain:\n%s", out)
	}
}

func TestRenderStatusBarStripsControls(t *testing.T) {
	if raw := testStyles.renderStatusBar(statusInfo{Err: "boom\r\x1b]0;title\x07"}, 100); strings.ContainsAny(raw, "\r\x07") || strings.Contains(raw, "\x1b]0") {
		t.Errorf("status bar passed control chars: %q", raw)
	}
}

func TestRenderFilterBarMarksTruncatedViews(t *testing.T) {
	views := []config.View{{Name: "Team"}, {Name: "Mine"}}
	out := ansi.Strip(testStyles.renderFilterBar(views, 0, map[string]int{"Team": 50, "Mine": 3}, map[string]bool{"Team": true}, 80))
	if !strings.Contains(out, "Team (50+)") || !strings.Contains(out, "Mine (3)") {
		t.Errorf("filter bar = %q", out)
	}
}

// renderDetailNow renders pr's description synchronously, as the model does
// in the background.
func renderDetailNow(sty styles, pr *github.PR, rs engine.PRState, width, height int) string {
	return renderDetailAt(sty, pr, rs, 0, width, height)
}

// renderDetailAt is renderDetailNow scrolled down by scroll lines.
func renderDetailAt(sty styles, pr *github.PR, rs engine.PRState, scroll, width, height int) string {
	var desc []prbody.Line
	if pr != nil {
		desc = prbody.Render(clean(pr.Body), width)
	}
	return sty.renderDetail(pr, rs, desc, true, "", testNow, scroll, width, height)
}

// #30: new commits since your review mark the row (+, bold status) and
// add a line to the detail pane.
func TestNewCommitsSinceMyReview(t *testing.T) {
	pr := samplePR(1, "T") // head abc1234def
	plain := ansi.Strip(tokyo.renderRow(pr, 80, false, true))
	if !strings.HasPrefix(plain, " ● Ready") {
		t.Errorf("never-reviewed row = %q", plain)
	}
	pr.MyReviewState, pr.MyReviewSHA = "APPROVED", pr.HeadSHA
	if got := ansi.Strip(tokyo.renderRow(pr, 80, false, true)); got != plain || sinceMyReview(pr) != "" {
		t.Errorf("reviewed-at-head row = %q, detail %q", got, sinceMyReview(pr))
	}

	pr.MyReviewSHA = "9f3c2a1b7e"
	row := tokyo.renderRow(pr, 80, false, true)
	if got := ansi.Strip(row); !strings.HasPrefix(got, "+● Ready") {
		t.Errorf("row = %q", got)
	}
	if !strings.HasPrefix(row, "\x1b[1;") || strings.HasPrefix(tokyo.renderRow(samplePR(1, "T"), 80, false, true), "\x1b[1;") {
		t.Errorf("only the marked row's status should be bold: %q", row)
	}
	for _, c := range []struct{ state, sha, want string }{
		{"APPROVED", "9f3c2a1b7e", "+ New commits since your approval (approved 9f3c2a1, now at abc1234)"},
		{"COMMENTED", "9f3c2a1b7e", "+ New commits since your review (reviewed 9f3c2a1, now at abc1234)"},
		{"CHANGES_REQUESTED", "", "+ New commits since your review (reviewed an earlier commit, now at abc1234)"},
		{"FORCE", "9f3c2a1b7e", "+ Force-pushed since your approval (approved 9f3c2a1, now at abc1234)"},
	} {
		pr.MyReviewAt, pr.ForcePushedAt = time.Time{}, time.Time{}
		if c.state == "FORCE" {
			c.state = "APPROVED"
			pr.MyReviewAt = time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
			pr.ForcePushedAt = pr.MyReviewAt.Add(time.Hour)
		}
		pr.MyReviewState, pr.MyReviewSHA = c.state, c.sha
		out := renderDetailNow(tokyo, &pr, engine.PRState{}, 100, 30)
		if !strings.Contains(ansi.Strip(out), c.want) {
			t.Errorf("%s: detail missing %q:\n%s", c.state, c.want, ansi.Strip(out))
		}
	}
}

func TestThreadLines(t *testing.T) {
	ts := []engine.ThreadRating{
		{ID: "a", Path: "parser.go", Line: 42, Severity: "blocking", Status: "still_there", Replied: true},
		{ID: "b", Path: "api.go", Line: 10, Severity: "blocking", Status: "looks_fixed", Replied: true},
		{ID: "c", Path: "db.go", Line: 7, Severity: "nit", Status: "not_an_issue", Reason: "retry already bounded"},
	}
	open := []github.OpenThread{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	got := strings.Join(lines(strings.Join(testStyles.threadLines(ts, open, true), "\n")), "\n")
	want := "Open threads (3)\n" +
		"  ✓ parser.go:42  blocking  still there  (replied) ← holds auto-approve\n" +
		"  ✓ api.go:10     blocking  looks fixed  (replied) ← holds auto-approve\n" +
		"  ✗ db.go:7       nit       disagree: retry already bounded"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if l := testStyles.threadLines(nil, open, true); l != nil {
		t.Errorf("empty ratings gave %v", l)
	}
	pr := samplePR(1, "t")
	if out := ansi.Strip(renderDetailNow(testStyles, &pr, engine.PRState{}, 80, 30)); strings.Contains(out, "Open threads") {
		t.Error("detail without threads shows Open threads")
	}
	pr.OpenThreads = open
	out := ansi.Strip(testStyles.renderDetail(&pr, engine.PRState{Threads: ts, ThreadsHold: true}, nil, true, "", testNow, 0, 80, 40))
	if !strings.Contains(out, "Open threads (3)") || !strings.Contains(out, "parser.go:42") || !strings.Contains(out, "holds auto-approve") {
		t.Errorf("detail missing threads:\n%s", out)
	}
	ts[2].Reason = "bad\x1b[31m\nline"
	l := testStyles.threadLines(ts, open, true)
	if joined := ansi.Strip(strings.Join(l, "")); len(l) != 4 || strings.ContainsAny(joined, "\x1b\n") {
		t.Errorf("untrusted reason not flattened: %q", l)
	}
}

// Threads resolved since the review are no longer open, so they're left out
// and the header counts only what's listed.
func TestThreadLinesDropsResolved(t *testing.T) {
	ts := []engine.ThreadRating{
		{ID: "a", Path: "parser.go", Line: 42, Severity: "blocking", Status: "still_there"},
		{ID: "b", Path: "api.go", Line: 10, Severity: "blocking", Status: "looks_fixed"},
	}
	got := strings.Join(lines(strings.Join(testStyles.threadLines(ts, []github.OpenThread{{ID: "b"}}, true), "\n")), "\n")
	want := "Open threads (1)\n" +
		"  ✓ api.go:10  blocking  looks fixed ← holds auto-approve"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if l := testStyles.threadLines(ts, nil, true); l != nil {
		t.Errorf("all resolved gave %v", l)
	}
}

// With auto-approve off (or no_blocking_comments off) nothing is held.
func TestThreadLinesNoHoldMarkerWhenNothingHolds(t *testing.T) {
	ts := []engine.ThreadRating{{ID: "a", Path: "parser.go", Line: 42, Severity: "blocking", Status: "still_there"}}
	got := strings.Join(lines(strings.Join(testStyles.threadLines(ts, []github.OpenThread{{ID: "a"}}, false), "\n")), "\n")
	if strings.Contains(got, "holds auto-approve") {
		t.Errorf("hold marker shown while nothing holds:\n%s", got)
	}
}

// A file-level thread has no line: show the path alone, and pad wide
// characters by the cells they take, so columns still line up.
func TestThreadLinesFileLevelAndWidePaths(t *testing.T) {
	ts := []engine.ThreadRating{
		{ID: "a", Path: "文档.go", Line: 3, Severity: "nit", Status: "still_there"},
		{ID: "b", Path: "README.md", Severity: "nit", Status: "still_there"},
	}
	open := []github.OpenThread{{ID: "a"}, {ID: "b"}}
	got := strings.Join(lines(strings.Join(testStyles.threadLines(ts, open, true), "\n")), "\n")
	want := "Open threads (2)\n" +
		"  ✓ 文档.go:3  nit       still there\n" +
		"  ✓ README.md  nit       still there"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestRenderRowDimsSelectionWithoutFocus(t *testing.T) {
	pr := samplePR(1, "one")
	focused := testStyles.renderRow(pr, 50, true, true)
	unfocused := testStyles.renderRow(pr, 50, true, false)
	plain := testStyles.renderRow(pr, 50, false, true)
	if focused == unfocused {
		t.Error("the selected row should lose its highlight when the list doesn't have focus")
	}
	if unfocused == plain {
		t.Error("the selected row should still stand out when the list doesn't have focus")
	}
	if ansi.Strip(unfocused) != ansi.Strip(focused) {
		t.Errorf("only styling should change: %q vs %q", ansi.Strip(unfocused), ansi.Strip(focused))
	}
}
