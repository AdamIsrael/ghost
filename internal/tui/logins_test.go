package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/AdamIsrael/ghost/internal/engine"
	"github.com/AdamIsrael/ghost/internal/preflight"
)

var startupChecks = []preflight.Result{{Name: "git", OK: true}, {Name: "gh", OK: true}, {Name: "claude", OK: true}}

func withChecks(t *testing.T, fe *fakeEngine, checks []preflight.Result) tea.Model {
	t.Helper()
	fe.changes = make(chan struct{}, 1)
	return send(t, New(Options{Views: twoViews, MaxDailyCostUSD: 10, Engine: fe, Checks: checks}),
		tea.WindowSizeMsg{Width: 200, Height: 30}, result("Team", samplePR(1, "First")))
}

// statusLine is the bottom line of the screen.
func statusLine(m tea.Model) string {
	ls := strings.Split(strings.TrimRight(screen(m), "\n"), "\n")
	return ls[len(ls)-1]
}

func TestStatusBarUsesLatestLogins(t *testing.T) {
	fe := &fakeEngine{snap: engine.Snapshot{LoginHeld: true, Logins: []preflight.Result{
		{Name: "gh", OK: true}, {Name: "claude", Detail: "not logged in", Fix: "run claude auth login"}}}}
	line := statusLine(withChecks(t, fe, startupChecks))
	for _, want := range []string{"git ✓ gh ✓ claude ✗", "⚠ claude: not logged in — run claude auth login"} {
		if !strings.Contains(line, want) {
			t.Errorf("status bar missing %q:\n%s", want, line)
		}
	}
}

func TestStatusBarLoginsRecovered(t *testing.T) {
	startup := []preflight.Result{{Name: "git", OK: true}, {Name: "gh", OK: true}, {Name: "claude", Detail: "not logged in", Fix: "run claude auth login"}}
	fe := &fakeEngine{snap: engine.Snapshot{Logins: []preflight.Result{{Name: "gh", OK: true}, {Name: "claude", OK: true}}}}
	line := statusLine(withChecks(t, fe, startup))
	if !strings.Contains(line, "claude ✓") || strings.Contains(line, "not logged in") {
		t.Errorf("recovered login still shown as failing:\n%s", line)
	}
}

func TestStatusBarLoginWarningAfterError(t *testing.T) {
	si := statusInfo{MaxDailyUSD: 10, Err: "Team: rate limited",
		Checks: []preflight.Result{{Name: "gh", Detail: "token expired", Fix: "run gh auth login"}}}
	out := ansi.Strip(testStyles.renderStatusBar(si, 250))
	e, w := strings.Index(out, "Team: rate limited"), strings.Index(out, "⚠ gh: token expired — run gh auth login")
	if e < 0 || w < 0 || w < e {
		t.Errorf("want the error, then the login warning: %q", out)
	}
}
