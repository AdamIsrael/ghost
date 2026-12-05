package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/AdamIsrael/ghost/internal/agent"
	"github.com/AdamIsrael/ghost/internal/config"
	"github.com/AdamIsrael/ghost/internal/github"
	"github.com/AdamIsrael/ghost/internal/store"
)

// postPending posts PR n's review the way Ghost picks by default.
func (h *harness) postPending(n int) error {
	_, err := h.e.PostPending(context.Background(), "o/r", n, 0, "")
	return err
}

// readyReview runs PR 1 through review until it is ready to post.
func (h *harness) readyReview(t *testing.T) {
	t.Helper()
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	h.waitAudit(t, 1, "ready to post")
}

// autoApproving: auto-approve sends approvals itself (no confirm), and the
// agent approves with one nit, so a comment post would lead to an approval.
func autoApproving(t *testing.T) *harness {
	return approvingHarness(t, func(c *config.Config) { c.AutoApprove.RequireConfirm = false })
}

func TestPostAsApprove(t *testing.T) {
	h := autoApproving(t)
	h.readyReview(t)
	out, err := h.e.PostPending(context.Background(), "o/r", 1, 0, github.EventApprove)
	if err != nil {
		t.Fatal(err)
	}
	if h.postCount() != 1 {
		t.Fatalf("posts = %d, want 1", h.postCount())
	}
	p := h.postAt(0)
	if p.Event != "APPROVE" || !strings.HasPrefix(p.Body, "Looks good.") || len(p.Comments) != 1 {
		t.Errorf("post = %+v", p)
	}
	if out != "APPROVE with 1 inline comments" {
		t.Errorf("outcome = %q", out)
	}
	r, _ := h.st.LatestReview("o/r", 1)
	if r.Approval != store.ApprovalApproved || r.ApprovalNote != "approved by you when posting" {
		t.Errorf("approval = %q (%q)", r.Approval, r.ApprovalNote)
	}
	for i := 0; i < 3; i++ { // rechecks must not approve again (a busy recheck drops a poll)
		waitRecheckIdle(t, h)
		h.poll("Team", ghPR(1, "sha1"))
	}
	waitRecheckIdle(t, h)
	if h.approveCount() != 0 {
		t.Errorf("auto-approve sent %d more approvals", h.approveCount())
	}
}

func TestPostAsCommentAndRequestChanges(t *testing.T) {
	h := newHarness(t, nil) // the agent asks for changes
	h.readyReview(t)
	if _, err := h.e.PostPending(context.Background(), "o/r", 1, 0, github.EventComment); err != nil {
		t.Fatal(err)
	}
	if p := h.postAt(0); p.Event != "COMMENT" {
		t.Errorf("event = %s, want COMMENT", p.Event)
	}
	if r, _ := h.st.LatestReview("o/r", 1); r.Verdict != string(agent.RequestChanges) || r.PostEvent != "COMMENT" {
		t.Errorf("verdict %q post event %q", r.Verdict, r.PostEvent)
	}

	h2 := approvingHarness(t, nil)
	h2.readyReview(t)
	if _, err := h2.e.PostPending(context.Background(), "o/r", 1, 0, github.EventRequestChanges); err != nil {
		t.Fatal(err)
	}
	if p := h2.postAt(0); p.Event != "REQUEST_CHANGES" {
		t.Errorf("event = %s, want REQUEST_CHANGES", p.Event)
	}
}

func TestPostDefaultEventFromVerdict(t *testing.T) {
	h := approvingHarness(t, nil)
	h.readyReview(t)
	if err := h.postPending(1); err != nil {
		t.Fatal(err)
	}
	if p := h.postAt(0); p.Event != "COMMENT" {
		t.Errorf("approve verdict posted as %s, want COMMENT", p.Event)
	}
}

func TestPostUnknownEventRejected(t *testing.T) {
	h := newHarness(t, nil)
	h.readyReview(t)
	_, err := h.e.PostPending(context.Background(), "o/r", 1, 0, "MERGE")
	if err == nil || err.Error() != `unknown review type "MERGE"` {
		t.Fatalf("err = %v", err)
	}
	if h.postCount() != 0 || h.state(1) != store.Ready {
		t.Errorf("posts %d state %s", h.postCount(), h.state(1))
	}
}

func TestPostApproveRetryUsesStoredEvent(t *testing.T) {
	for _, onGH := range []bool{true, false} {
		h := autoApproving(t)
		h.postFn = func(github.ReviewPost) (github.PostResult, error) {
			return github.PostResult{}, errors.New("connection reset")
		}
		h.readyReview(t)
		if _, err := h.e.PostPending(context.Background(), "o/r", 1, 0, github.EventApprove); err == nil {
			t.Fatal("want error")
		}
		if r, _ := h.st.LatestReview("o/r", 1); r.State != store.PostUnknown || r.PostEvent != "APPROVE" {
			t.Fatalf("state %s post event %q", r.State, r.PostEvent)
		}
		h.mu.Lock()
		h.onGH, h.postFn = onGH, nil
		h.mu.Unlock()
		if _, err := h.e.PostPending(context.Background(), "o/r", 1, 0, ""); err != nil {
			t.Fatal(err)
		}
		r, _ := h.st.LatestReview("o/r", 1)
		if onGH {
			if h.postCount() != 1 || r.ApprovalNote != "approved by you when posting (found on GitHub from the earlier attempt)" {
				t.Errorf("found: posts %d note %q", h.postCount(), r.ApprovalNote)
			}
		} else if h.postCount() != 2 || h.postAt(1).Event != "APPROVE" || r.ApprovalNote != "approved by you when posting" {
			t.Errorf("retry: posts %d note %q", h.postCount(), r.ApprovalNote)
		}
		if r.Approval != store.ApprovalApproved || h.approveCount() != 0 {
			t.Errorf("approval %q, separate approvals %d", r.Approval, h.approveCount())
		}
	}
}

func TestPostApproveOwnPRDowngraded(t *testing.T) {
	h := approvingHarness(t, nil)
	h.postFn = func(github.ReviewPost) (github.PostResult, error) { return github.PostResult{Downgraded: true}, nil }
	h.readyReview(t)
	out, err := h.e.PostPending(context.Background(), "o/r", 1, 0, github.EventApprove)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "posted as a comment: GitHub refused the approval (it doesn't allow approving your own pull request)") {
		t.Errorf("outcome = %q", out)
	}
	// Not approved: auto-approve's rules decide, as for a comment (confirm is on, so pending).
	waitFor(t, "approval pending", func() bool { return h.approval(1) == store.ApprovalPending })
}

func TestVerdictNoteOnlyForRequestChanges(t *testing.T) {
	cases := []struct {
		summary, note, event, want string
	}{
		{"S", "N", github.EventRequestChanges, "S\n\nN\n"},
		{"S", "N", github.EventApprove, "S\n"},
		{"S", "N", github.EventComment, "S\n"},
		{"S\n\nN", "", github.EventApprove, "S\n\nN\n"}, // saved before the note was kept apart
	}
	for _, c := range cases {
		h := newHarness(t, nil)
		h.readyReview(t)
		r, _ := h.st.LatestReview("o/r", 1)
		r.Summary, r.VerdictNote = c.summary, c.note
		if err := h.st.SaveReview(r); err != nil {
			t.Fatal(err)
		}
		if _, err := h.e.PostPending(context.Background(), "o/r", 1, 0, c.event); err != nil {
			t.Fatal(err)
		}
		if got := h.postAt(0).Body; got != c.want+marker(r.ID) {
			t.Errorf("%s with note %q: body = %q", c.event, c.note, got)
		}
	}
}

// The prompt names the review the user read; a newer one isn't posted in
// its place.
func TestPostRefusesAReviewOtherThanTheOneShown(t *testing.T) {
	h := approvingHarness(t, nil)
	h.readyReview(t)
	r, _ := h.st.LatestReview("o/r", 1)
	_, err := h.e.PostPending(context.Background(), "o/r", 1, r.ID+1, github.EventApprove)
	if err == nil || err.Error() != "a newer review is ready; press P again" {
		t.Fatalf("err = %v", err)
	}
	if h.postCount() != 0 || h.state(1) != store.Ready {
		t.Errorf("posts %d state %s", h.postCount(), h.state(1))
	}
	if _, err := h.e.ApprovalBlockers(context.Background(), "o/r", 1, r.ID+1); err == nil || err.Error() != "a newer review is ready; press P again" {
		t.Errorf("blockers err = %v", err)
	}
	if _, err := h.e.PostPending(context.Background(), "o/r", 1, r.ID, github.EventApprove); err != nil {
		t.Errorf("the shown review: %v", err)
	}
}

// The note goes into the body for a request for changes, so the secrets
// scan covers it too.
func TestVerdictNoteIsSecretScanned(t *testing.T) {
	h := newHarness(t, nil)
	h.readyReview(t)
	r, _ := h.st.LatestReview("o/r", 1)
	r.VerdictNote = "Changes requested because 1 open thread is still unresolved: AKIA" + strings.Repeat("Q", 16) + "."
	if err := h.st.SaveReview(r); err != nil {
		t.Fatal(err)
	}
	if _, err := h.e.PostPending(context.Background(), "o/r", 1, 0, github.EventRequestChanges); err == nil {
		t.Fatal("want blocked")
	}
	if h.postCount() != 0 || h.state(1) != store.Blocked {
		t.Errorf("posts %d state %s", h.postCount(), h.state(1))
	}
}
