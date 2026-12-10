package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/AdamIsrael/ghost/internal/config"
	"github.com/AdamIsrael/ghost/internal/github"
	"github.com/AdamIsrael/ghost/internal/poller"
	"github.com/AdamIsrael/ghost/internal/prbody"
)

var twoViews = []config.View{{Name: "Team", Query: "qa"}, {Name: "Mine", Query: "qb"}}

func key(s string) tea.KeyPressMsg {
	switch s {
	case "right":
		return tea.KeyPressMsg{Code: tea.KeyRight}
	case "left":
		return tea.KeyPressMsg{Code: tea.KeyLeft}
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "shift+tab":
		return tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "pgup":
		return tea.KeyPressMsg{Code: tea.KeyPgUp}
	case "pgdown":
		return tea.KeyPressMsg{Code: tea.KeyPgDown}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

func send(t *testing.T, m tea.Model, msgs ...tea.Msg) tea.Model {
	t.Helper()
	for _, msg := range msgs {
		m, _ = m.Update(msg)
	}
	return m
}

func screen(m tea.Model) string { return ansi.Strip(m.View().Content) }

func result(view string, prs ...github.PR) resultMsg {
	return resultMsg(poller.Result{View: view, PRs: prs, At: time.Now()})
}

func TestShowsPolledPRsAndDetail(t *testing.T) {
	m := send(t, New(Options{Views: twoViews, MaxDailyCostUSD: 10}),
		tea.WindowSizeMsg{Width: 120, Height: 20},
		result("Team", samplePR(1, "First PR"), samplePR(2, "Second PR")),
	)
	out := screen(m)
	for _, want := range []string{"Team (2)", "Mine (…)", "First PR", "Second PR", "o/r#1  First PR", "Spend today $0.00 / $10.00"} {
		if !strings.Contains(out, want) {
			t.Errorf("screen missing %q:\n%s", want, out)
		}
	}
	m = send(t, m, key("j"))
	if !strings.Contains(screen(m), "o/r#2  Second PR") {
		t.Errorf("j did not move selection:\n%s", screen(m))
	}
	m = send(t, m, key("j"), key("k"))
	if !strings.Contains(screen(m), "o/r#1  First PR") {
		t.Error("k did not move selection up / j moved past end")
	}
}

func TestSwitchViews(t *testing.T) {
	m := send(t, New(Options{Views: twoViews}), tea.WindowSizeMsg{Width: 100, Height: 15}, result("Team", samplePR(1, "First PR")))
	m = send(t, m, key("right"))
	if !strings.Contains(screen(m), "First PR") {
		t.Errorf("right should no longer switch views:\n%s", screen(m))
	}
	m = send(t, m, key("tab"))
	if out := screen(m); !strings.Contains(out, "Loading…") || strings.Contains(out, "First PR") {
		t.Errorf("tab should show Mine (loading):\n%s", out)
	}
	m = send(t, m, key("tab"))
	if !strings.Contains(screen(m), "First PR") {
		t.Error("tab should wrap back to Team")
	}
	m = send(t, m, key("shift+tab"))
	if !strings.Contains(screen(m), "Loading…") {
		t.Error("shift+tab should wrap to Mine")
	}
}

func TestEmptyViewAndErrors(t *testing.T) {
	m := send(t, New(Options{Views: twoViews}), tea.WindowSizeMsg{Width: 120, Height: 15}, result("Team"))
	if !strings.Contains(screen(m), "No pull requests match this view") {
		t.Errorf("empty message missing:\n%s", screen(m))
	}
	m = send(t, m, resultMsg(poller.Result{View: "Team", Err: errors.New("rate limited"), At: time.Now()}))
	if !strings.Contains(screen(m), "Team: rate limited") {
		t.Errorf("error not shown:\n%s", screen(m))
	}
	m = send(t, m, result("Team", samplePR(1, "Back")))
	if strings.Contains(screen(m), "rate limited") {
		t.Error("error should clear after the view succeeds")
	}
}

func TestErrorKeepsPreviousPRs(t *testing.T) {
	m := send(t, New(Options{Views: twoViews}), tea.WindowSizeMsg{Width: 120, Height: 15},
		result("Team", samplePR(1, "Keep me")),
		resultMsg(poller.Result{View: "Team", Err: errors.New("boom"), At: time.Now()}))
	if !strings.Contains(screen(m), "Keep me") {
		t.Error("a failed poll should not erase the last good results")
	}
}

func TestCursorClampedWhenListShrinks(t *testing.T) {
	m := send(t, New(Options{Views: twoViews}), tea.WindowSizeMsg{Width: 120, Height: 15},
		result("Team", samplePR(1, "a"), samplePR(2, "b"), samplePR(3, "c")), key("j"), key("j"),
		result("Team", samplePR(9, "only")))
	if !strings.Contains(screen(m), "o/r#9  only") {
		t.Errorf("cursor not clamped:\n%s", screen(m))
	}
}

func TestOpenSelectedPR(t *testing.T) {
	var opened string
	m := send(t, New(Options{Views: twoViews, OpenURL: func(u string) error { opened = u; return nil }}),
		tea.WindowSizeMsg{Width: 120, Height: 15}, result("Team", samplePR(1, "x")))
	_, cmd := m.Update(key("o"))
	if cmd == nil {
		t.Fatal("o returned no command")
	}
	cmd()
	if opened != "https://github.com/o/r/pull/1" {
		t.Errorf("opened %q", opened)
	}
	_, cmd = m.Update(key("enter"))
	if cmd == nil {
		t.Fatal("enter returned no command")
	}
}

func TestRefreshAndQuit(t *testing.T) {
	polled := 0
	m := New(Options{Views: twoViews, PollNow: func() { polled++ }})
	m2, _ := m.Update(key("R"))
	if polled != 1 {
		t.Errorf("R called PollNow %d times", polled)
	}
	_, cmd := m2.Update(key("q"))
	if cmd == nil {
		t.Fatal("q returned no command")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Error("q should quit")
	}
}

func TestInitWaitsForResults(t *testing.T) {
	ch := make(chan poller.Result, 1)
	ch <- poller.Result{View: "Team", At: time.Now()}
	cmd := New(Options{Views: twoViews, Results: ch}).Init()
	if cmd == nil {
		t.Fatal("Init should wait on the results channel")
	}
	if msg, ok := cmd().(resultMsg); !ok || msg.View != "Team" {
		t.Errorf("Init cmd returned %#v", msg)
	}
	if New(Options{Views: twoViews}).Init() != nil {
		t.Error("Init with no results channel should return nil")
	}
}

func TestPollDisabledMessage(t *testing.T) {
	m := send(t, New(Options{Views: twoViews, PollDisabled: "GitHub unavailable: not logged in"}), tea.WindowSizeMsg{Width: 120, Height: 10})
	if !strings.Contains(screen(m), "GitHub unavailable: not logged in") {
		t.Errorf("disabled reason missing:\n%s", screen(m))
	}
}

func TestNoViews(t *testing.T) {
	m := send(t, New(Options{}), tea.WindowSizeMsg{Width: 100, Height: 10}, key("right"), key("left"), key("j"), key("o"))
	if !strings.Contains(screen(m), "No views configured") {
		t.Errorf("no-views hint missing:\n%s", screen(m))
	}
}

func TestNarrowTerminal(t *testing.T) {
	m := send(t, New(Options{Views: twoViews}), tea.WindowSizeMsg{Width: 40, Height: 4}, result("Team", samplePR(1, "Tiny")))
	out := screen(m)
	if !strings.Contains(out, "Tiny") {
		t.Errorf("list missing in narrow layout:\n%s", out)
	}
	m = send(t, m, tea.WindowSizeMsg{Width: 5, Height: 1})
	screen(m) // must not panic
}

func TestUsesAltScreen(t *testing.T) {
	if !New(Options{}).View().AltScreen {
		t.Error("View should request the alternate screen")
	}
}

func TestPartialResultShowsPRsAndWarning(t *testing.T) {
	m := send(t, New(Options{Views: twoViews}), tea.WindowSizeMsg{Width: 160, Height: 15},
		resultMsg(poller.Result{View: "Team", PRs: []github.PR{samplePR(1, "Visible")}, Err: errors.New("6 PRs hidden: SAML"), At: time.Now()}))
	out := screen(m)
	if !strings.Contains(out, "Visible") || !strings.Contains(out, "Team: 6 PRs hidden") {
		t.Errorf("want visible PR and hidden-PR warning:\n%s", out)
	}
}

func TestStatusErrorPrefersTotalFailures(t *testing.T) {
	m := send(t, New(Options{Views: twoViews}), tea.WindowSizeMsg{Width: 200, Height: 10},
		resultMsg(poller.Result{View: "Team", PRs: []github.PR{samplePR(1, "x")}, Err: &github.PartialError{Hidden: 6, Reason: "SAML"}, At: time.Now()}),
		resultMsg(poller.Result{View: "Mine", Err: errors.New("HTTP 502"), At: time.Now()}))
	if out := screen(m); !strings.Contains(out, "Mine: HTTP 502") {
		t.Errorf("a total failure should outrank a partial warning:\n%s", out)
	}
}

// longPR is a PR whose body is "line 0" through "line 49", one per paragraph.
func longPR(n int, title string) github.PR {
	pr := samplePR(n, title)
	var body []string
	for i := 0; i < 50; i++ {
		body = append(body, fmt.Sprintf("line %d", i))
	}
	pr.Body = strings.Join(body, "\n\n")
	return pr
}

// withBody delivers prs' rendered descriptions at the model's current detail
// width, as the background render would; send drops commands.
func withBody(t *testing.T, m tea.Model, prs ...github.PR) tea.Model {
	t.Helper()
	w := m.(Model).detailWidth()
	for _, pr := range prs {
		m = send(t, m, bodyMsg{bodyKey{pr.Body, w}, prbody.Render(clean(pr.Body), w)})
	}
	return m
}

func scrollModel(t *testing.T, prs ...github.PR) tea.Model {
	t.Helper()
	m := send(t, New(Options{Views: twoViews}), tea.WindowSizeMsg{Width: 120, Height: 20}, result("Team", prs...))
	return withBody(t, m, prs...)
}

func repeat(k string, n int) []tea.Msg {
	ms := make([]tea.Msg, n)
	for i := range ms {
		ms[i] = key(k)
	}
	return ms
}

func TestRightFocusesDetailAndScrolls(t *testing.T) {
	m := scrollModel(t, longPR(1, "First PR"), longPR(2, "Second PR"))
	if !strings.Contains(screen(m), "o/r#1  First PR") {
		t.Fatalf("detail heading missing:\n%s", screen(m))
	}
	m = send(t, m, key("right"))
	m = send(t, m, repeat("j", 5)...)
	if out := screen(m); !strings.Contains(out, "line 3") || strings.Contains(out, "o/r#1  First PR") || strings.Contains(out, "o/r#2  Second PR") {
		t.Errorf("j with details focused should scroll the pane, not move the cursor:\n%s", out)
	}
	m = send(t, m, key("left"), key("j"))
	if !strings.Contains(screen(m), "o/r#2  Second PR") {
		t.Errorf("after left, j should move to PR 2:\n%s", screen(m))
	}
}

func TestDetailPageKeys(t *testing.T) {
	m := scrollModel(t, longPR(1, "First PR"))
	m = send(t, m, key("right"), key("pgdown"))
	if out := screen(m); strings.Contains(out, "line 0") || strings.Contains(out, "o/r#1  First PR") {
		t.Errorf("pgdown should scroll a page:\n%s", out)
	}
	m = send(t, m, key("pgup"))
	if !strings.Contains(screen(m), "o/r#1  First PR") {
		t.Errorf("pgup should scroll back to the top:\n%s", screen(m))
	}
}

func TestDetailScrollClampsAtBottom(t *testing.T) {
	m := scrollModel(t, longPR(1, "First PR"))
	m = send(t, m, key("right"))
	m = send(t, m, repeat("down", 500)...)
	if strings.Contains(screen(m), "↓") {
		t.Fatalf("should be at the bottom:\n%s", screen(m))
	}
	m = send(t, m, key("up"))
	if !strings.Contains(screen(m), "↓ 2 more") {
		t.Errorf("one up from the bottom should show the indicator (2 lines: the one scrolled off plus the indicator row):\n%s", screen(m))
	}
}

func TestDetailScrollResetsOnSelectionChange(t *testing.T) {
	m := scrollModel(t, longPR(1, "First PR"), longPR(2, "Second PR"))
	m = send(t, m, key("right"))
	m = send(t, m, repeat("j", 5)...)
	m = send(t, m, key("left"), key("j"), key("right"))
	if !strings.Contains(screen(m), "o/r#2  Second PR") {
		t.Errorf("a new selection should start at the top:\n%s", screen(m))
	}
	m = send(t, m, repeat("j", 5)...)
	m = send(t, m, key("tab"), key("shift+tab"))
	if !strings.Contains(screen(m), "o/r#1  First PR") {
		t.Errorf("a view change should start at the top:\n%s", screen(m))
	}
}

func TestDetailScrollNoopWhenFits(t *testing.T) {
	m := scrollModel(t, samplePR(1, "First PR"))
	m = send(t, m, key("right"))
	before := screen(m)
	if !strings.Contains(before, "o/r#1  First PR") {
		t.Fatalf("right should keep the PR on screen:\n%s", before)
	}
	m = send(t, m, repeat("j", 3)...)
	if after := screen(m); after != before {
		t.Errorf("scrolling a pane that fits should change nothing:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestNarrowTerminalIgnoresDetailFocus(t *testing.T) {
	m := scrollModel(t, longPR(1, "First PR"), longPR(2, "Second PR"))
	m = send(t, m, key("right"), tea.WindowSizeMsg{Width: 40, Height: 20}, key("j"))
	if c := m.(Model).cursor; c != 1 {
		t.Errorf("with no details pane, j should move the cursor; cursor = %d", c)
	}
}

func TestListPageKeys(t *testing.T) {
	var prs []github.PR
	for i := 1; i <= 30; i++ {
		prs = append(prs, samplePR(i, fmt.Sprintf("PR %d", i)))
	}
	m := send(t, New(Options{Views: twoViews}), tea.WindowSizeMsg{Width: 120, Height: 12}, result("Team", prs...))
	m = send(t, m, key("pgdown"))
	if c := m.(Model).cursor; c != 10 {
		t.Errorf("pgdown: cursor = %d, want 10", c)
	}
	m = send(t, m, key("pgup"))
	if c := m.(Model).cursor; c != 0 {
		t.Errorf("pgup: cursor = %d, want 0", c)
	}
	m = send(t, m, repeat("pgdown", 5)...)
	if c := m.(Model).cursor; c != 29 {
		t.Errorf("pgdown past the end: cursor = %d, want 29", c)
	}
}

func TestDetailScrollResetsWhenPollSwapsSelection(t *testing.T) {
	first, second := longPR(1, "First PR"), longPR(2, "Second PR")
	m := scrollModel(t, first, second)
	m = send(t, m, key("right"))
	m = send(t, m, repeat("j", 5)...)
	// A poll reorders the view, so the cursor's index now holds PR 2.
	m = send(t, m, result("Team", second, first))
	if !strings.Contains(screen(m), "o/r#2  Second PR") {
		t.Errorf("a poll that changes the selected PR should start its details at the top:\n%s", screen(m))
	}
	// A poll that keeps the same PR selected keeps the scroll.
	m = send(t, m, repeat("j", 5)...)
	m = send(t, m, result("Team", second, first))
	if strings.Contains(screen(m), "o/r#2  Second PR") {
		t.Errorf("a poll that keeps the selection should keep the scroll:\n%s", screen(m))
	}
}

func TestDetailFocusHeavyDivider(t *testing.T) {
	m := scrollModel(t, longPR(1, "First PR"))
	if out := screen(m); strings.Contains(out, "┃") || !strings.Contains(out, "│") {
		t.Fatalf("list focus should draw the light divider:\n%s", out)
	}
	m = send(t, m, key("right"))
	if out := screen(m); !strings.Contains(out, "┃") {
		t.Errorf("details focus should draw the heavy divider:\n%s", out)
	}
	m = send(t, m, key("left"))
	if strings.Contains(screen(m), "┃") {
		t.Errorf("back on the list, the divider should be light again:\n%s", screen(m))
	}
}
