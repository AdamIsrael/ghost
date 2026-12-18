package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/AdamIsrael/ghost/internal/config"
	"github.com/AdamIsrael/ghost/internal/github"
	"github.com/AdamIsrael/ghost/internal/store"
)

const (
	approveOff        = "approving is disabled for org:o (disable_approve)"
	requestChangesOff = "requesting changes is disabled for org:o (disable_request_changes)"
)

func disableApprove(c *config.Config)        { c.DisableApprove = config.ActionRules{"org:o"} }
func disableRequestChanges(c *config.Config) { c.DisableRequestChanges = config.ActionRules{"org:o"} }

func TestDisabledActionReasons(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.DisableApprove = config.ActionRules{"org:O"}
		c.DisableRequestChanges = config.ActionRules{"repo:o/r"}
	})
	for _, c := range []struct{ repo, event, want string }{
		{"o/r", github.EventApprove, "approving is disabled for org:O (disable_approve)"},
		{"o/r", github.EventRequestChanges, "requesting changes is disabled for repo:o/r (disable_request_changes)"},
		{"o/r", github.EventComment, ""},
		{"x/y", github.EventApprove, ""},
		{"o/other", github.EventRequestChanges, ""},
	} {
		if got := h.e.DisabledAction(c.repo, c.event); got != c.want {
			t.Errorf("DisabledAction(%q, %q) = %q, want %q", c.repo, c.event, got, c.want)
		}
	}
}

func TestDisabledRequestChangesPostsComment(t *testing.T) {
	h := newHarness(t, disableRequestChanges) // the agent's verdict is request_changes
	h.readyReview(t)
	r, _ := h.st.LatestReview("o/r", 1)
	r.Summary, r.VerdictNote = "S", "N"
	if err := h.st.SaveReview(r); err != nil {
		t.Fatal(err)
	}
	out, err := h.e.PostPending(context.Background(), "o/r", 1, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	p := h.postAt(0)
	if p.Event != github.EventComment {
		t.Errorf("event = %q, want COMMENT", p.Event)
	}
	if p.Body != "S\n\nN\n"+marker(r.ID) {
		t.Errorf("body = %q: the reason for requesting changes must be kept", p.Body)
	}
	if want := "posted as a comment: " + requestChangesOff; !strings.Contains(out, want) {
		t.Errorf("outcome = %q, want it to contain %q", out, want)
	}
}

func TestExplicitDisabledEventRefused(t *testing.T) {
	for _, c := range []struct {
		mutate func(*config.Config)
		event  string
		reason string
	}{
		{disableRequestChanges, github.EventRequestChanges, requestChangesOff},
		{disableApprove, github.EventApprove, approveOff},
	} {
		h := newHarness(t, c.mutate)
		h.readyReview(t)
		_, err := h.e.PostPending(context.Background(), "o/r", 1, 0, c.event)
		if err == nil || err.Error() != c.reason {
			t.Errorf("%s: err = %v, want %q", c.event, err, c.reason)
		}
		if h.postCount() != 0 || h.state(1) != store.Ready {
			t.Errorf("%s: posts = %d, state = %q; want nothing posted, still ready", c.event, h.postCount(), h.state(1))
		}
	}
}

func TestDisabledApproveBlocksAutoApprove(t *testing.T) {
	h := approvingHarness(t, func(c *config.Config) {
		c.AutoApprove.RequireConfirm = false
		disableApprove(c)
	})
	h.postedReview(t)
	r, _ := h.st.LatestReview("o/r", 1)
	if r.Approval != store.ApprovalNo || r.ApprovalNote != approveOff || h.approveCount() != 0 {
		t.Errorf("approval %q (%q), calls %d", r.Approval, r.ApprovalNote, h.approveCount())
	}
}

func TestApproveByHandRefusedWhenDisabled(t *testing.T) {
	h := newHarness(t, disableApprove)
	h.heads[7] = "sha7"
	err := h.e.ApproveByHand(context.Background(), "o/r", 7, "sha7")
	if err == nil || err.Error() != approveOff || h.approveCount() != 0 {
		t.Errorf("err %v, approvals %d", err, h.approveCount())
	}
}

// noteReview readies PR 1's request_changes review with summary "S" and
// verdict note "N".
func noteReview(t *testing.T, h *harness) *store.Review {
	t.Helper()
	h.readyReview(t)
	r, _ := h.st.LatestReview("o/r", 1)
	r.Summary, r.VerdictNote = "S", "N"
	if err := h.st.SaveReview(r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestExplicitCommentKeepsNoteWhenRequestChangesDisabled(t *testing.T) {
	h := newHarness(t, disableRequestChanges)
	r := noteReview(t, h)
	// The P prompt's Enter sends COMMENT itself when requesting changes is off.
	out, err := h.e.PostPending(context.Background(), "o/r", 1, 0, github.EventComment)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.postAt(0).Body; got != "S\n\nN\n"+marker(r.ID) {
		t.Errorf("body = %q: the reason for requesting changes must be kept", got)
	}
	if want := "posted as a comment: " + requestChangesOff; !strings.Contains(out, want) {
		t.Errorf("outcome = %q, want it to contain %q", out, want)
	}
}

func TestDowngradedRetryKeepsNote(t *testing.T) {
	h := newHarness(t, disableRequestChanges)
	h.postFn = func(github.ReviewPost) (github.PostResult, error) {
		return github.PostResult{}, errors.New("connection reset")
	}
	r := noteReview(t, h)
	if err := h.postPending(1); err == nil || h.state(1) != store.PostUnknown {
		t.Fatalf("err %v state %s; want a post-unknown failure", err, h.state(1))
	}
	h.mu.Lock()
	h.postFn = nil
	h.mu.Unlock()
	if err := h.postPending(1); err != nil {
		t.Fatal(err)
	}
	last := h.postAt(h.postCount() - 1)
	if last.Event != github.EventComment || last.Body != "S\n\nN\n"+marker(r.ID) {
		t.Errorf("retry posted %s %q; want COMMENT with the note", last.Event, last.Body)
	}
}
