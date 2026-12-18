package tui

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/AdamIsrael/ghost/internal/engine"
	"github.com/AdamIsrael/ghost/internal/store"
)

func readyEngine(verdict string) *fakeEngine {
	return &fakeEngine{state: engine.PRState{Latest: &store.Review{ID: 7, State: store.Ready, Verdict: verdict, Summary: "S"}}}
}

// press sends k and runs whatever command it returns, until none is left.
func press(m tea.Model, k string) tea.Model {
	m, cmd := m.Update(key(k))
	for cmd != nil {
		m, cmd = m.Update(cmd())
	}
	return m
}

func TestPostPromptShowsChoices(t *testing.T) {
	for verdict, def := range map[string]string{"approve": "approve", "request_changes": "request changes", "comment": "comment"} {
		fe := readyEngine(verdict)
		m := press(withEngine(t, fe), "P")
		want := "Post o/r#1 as: c comment · r request changes · a approve (enter: " + def + ") · esc cancel"
		if got := m.(Model).statusErr(); got != want {
			t.Errorf("%s: prompt = %q, want %q", verdict, got, want)
		}
		// The key choices come first, so a narrow status bar still shows them.
		if out := screen(m); !strings.Contains(out, "Post o/r#1 as: c comment · r request changes · a approve") {
			t.Errorf("%s: choices not on screen:\n%s", verdict, out)
		}
		if len(fe.posted) != 0 {
			t.Errorf("%s: posted before a choice", verdict)
		}
	}
}

func TestPostPromptKeys(t *testing.T) {
	for k, want := range map[string]string{"c": "COMMENT", "r": "REQUEST_CHANGES", "enter": "APPROVE"} {
		fe := readyEngine("approve")
		fe.postOut = want + " with 0 inline comments"
		m := press(press(withEngine(t, fe), "P"), k)
		if len(fe.postEvents) != 1 || fe.postEvents[0] != want {
			t.Errorf("%s: events = %v, want [%s]", k, fe.postEvents, want)
		}
		if f := m.(Model).flash; f != "posted o/r#1: "+want+" with 0 inline comments" {
			t.Errorf("%s: flash = %q", k, f)
		}
	}
}

func TestPostPromptCancel(t *testing.T) {
	for _, k := range []string{"esc", "x"} {
		fe := readyEngine("approve")
		m := press(press(withEngine(t, fe), "P"), k)
		if len(fe.posted) != 0 || strings.Contains(screen(m), "Post o/r#1 as:") {
			t.Errorf("%s: posted %v:\n%s", k, fe.posted, screen(m))
		}
	}
}

func TestPostApproveWarnsFirst(t *testing.T) {
	fe := readyEngine("approve")
	fe.blockers = []string{"CI pending", "1 unresolved blocking threads"}
	m := press(press(withEngine(t, fe), "P"), "a")
	want := "⚠ CI pending · 1 unresolved blocking threads — approve o/r#1 anyway? y/n"
	if out := m.(Model).statusErr(); out != want || len(fe.posted) != 0 {
		t.Fatalf("no warning %q (posted %v):\n%s", want, fe.posted, out)
	}
	press(m, "n")
	if len(fe.posted) != 0 {
		t.Errorf("n posted %v", fe.posted)
	}
	press(press(press(withEngine(t, fe), "P"), "a"), "y")
	if len(fe.postEvents) != 1 || fe.postEvents[0] != "APPROVE" {
		t.Errorf("y: events = %v", fe.postEvents)
	}
}

func TestPostApproveWithoutBlockers(t *testing.T) {
	fe := readyEngine("approve")
	press(press(withEngine(t, fe), "P"), "a")
	if len(fe.postEvents) != 1 || fe.postEvents[0] != "APPROVE" {
		t.Errorf("events = %v", fe.postEvents)
	}
}

func TestPostApproveBlockersError(t *testing.T) {
	fe := readyEngine("approve")
	fe.blockersErr = errors.New("could not read the PR")
	m := press(press(withEngine(t, fe), "P"), "a")
	if len(fe.posted) != 0 || !strings.Contains(m.(Model).flash, "could not read the PR") {
		t.Errorf("posted %v flash %q", fe.posted, m.(Model).flash)
	}
}

func TestPostUnknownRetriesWithoutPrompt(t *testing.T) {
	fe := &fakeEngine{state: engine.PRState{Latest: &store.Review{State: store.PostUnknown, Summary: "S"}}}
	press(withEngine(t, fe), "P")
	if len(fe.postEvents) != 1 || fe.postEvents[0] != "" {
		t.Errorf("events = %v, want one retry with no type", fe.postEvents)
	}
}

func TestDetailShowsVerdictNote(t *testing.T) {
	fe := readyEngine("request_changes")
	fe.state.Latest.VerdictNote = "Changes requested because 1 open thread is still unresolved: a.go:3."
	if out := screen(withEngine(t, fe)); !strings.Contains(out, "still unresolved: a.go:3.") {
		t.Errorf("verdict note not shown:\n%s", out)
	}
}

// The prompt acts on the review the user read (id 7), not whatever is latest
// when the key arrives.
func TestPostPromptNamesTheReviewShown(t *testing.T) {
	fe := readyEngine("approve")
	press(press(withEngine(t, fe), "P"), "c")
	if len(fe.postIDs) != 1 || fe.postIDs[0] != 7 {
		t.Errorf("c: review ids = %v, want [7]", fe.postIDs)
	}
	fe = readyEngine("approve")
	fe.blockers = []string{"CI is pending"}
	press(press(press(withEngine(t, fe), "P"), "a"), "y")
	if len(fe.blockerIDs) != 1 || fe.blockerIDs[0] != 7 || len(fe.postIDs) != 1 || fe.postIDs[0] != 7 {
		t.Errorf("a,y: blocker ids = %v, post ids = %v, want [7] [7]", fe.blockerIDs, fe.postIDs)
	}
}

// A blockers result that arrives after another prompt opened is dropped:
// its reasons may already be out of date.
func TestBlockersIgnoredWhileAnotherPromptIsOpen(t *testing.T) {
	fe := readyEngine("approve")
	fe.blockers = []string{"CI is pending"}
	m := press(withEngine(t, fe), "P")
	m, fetch := m.Update(key("a")) // the blockers fetch is in flight
	m, _ = m.Update(key("a"))      // approve by hand opens its own prompt
	m, _ = m.Update(fetch())
	if m.(Model).approveAnyway != nil {
		t.Fatal("approve-anyway prompt opened over the approve-by-hand prompt")
	}
	m = press(m, "n")
	if m.(Model).approveAnyway != nil || len(fe.posted) != 0 {
		t.Errorf("posted %v", fe.posted)
	}
}

const (
	approveOff        = "approving is disabled for org:o (disable_approve)"
	requestChangesOff = "requesting changes is disabled for org:o (disable_request_changes)"
)

func TestPostPromptHidesDisabledActions(t *testing.T) {
	fe := readyEngine("request_changes")
	fe.disabled = map[string]string{"REQUEST_CHANGES": requestChangesOff}
	m := press(withEngine(t, fe), "P")
	want := "Post o/r#1 as: c comment · a approve (enter: comment) · esc cancel"
	if got := m.(Model).statusErr(); got != want {
		t.Errorf("prompt = %q, want %q", got, want)
	}
	press(m, "enter")
	if len(fe.postEvents) != 1 || fe.postEvents[0] != "COMMENT" {
		t.Errorf("enter posted %v, want [COMMENT]", fe.postEvents)
	}
}

func TestPostPromptDisabledKeyShowsReason(t *testing.T) {
	for k, c := range map[string]struct{ event, why string }{
		"a": {"APPROVE", approveOff},
		"r": {"REQUEST_CHANGES", requestChangesOff},
	} {
		fe := readyEngine("comment")
		fe.disabled = map[string]string{c.event: c.why}
		m := press(press(withEngine(t, fe), "P"), k)
		if len(fe.postEvents) != 0 || len(fe.blockerIDs) != 0 {
			t.Errorf("%s: posted %v, checked blockers %v; want neither", k, fe.postEvents, fe.blockerIDs)
		}
		if f := m.(Model).flash; f != c.why {
			t.Errorf("%s: flash = %q, want %q", k, f, c.why)
		}
	}
}

func TestApproveKeyRefusedWhenDisabled(t *testing.T) {
	fe := readyEngine("approve")
	fe.disabled = map[string]string{"APPROVE": approveOff}
	m := press(withEngine(t, fe), "a")
	if m.(Model).confirmApprove != nil || len(fe.approved) != 0 || len(fe.byHand) != 0 {
		t.Errorf("a should not prompt or approve: confirm %v, approved %v, by hand %v", m.(Model).confirmApprove, fe.approved, fe.byHand)
	}
	if f := m.(Model).flash; f != approveOff {
		t.Errorf("flash = %q, want %q", f, approveOff)
	}
}
