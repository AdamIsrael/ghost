package engine

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cli/go-gh/v2/pkg/api"

	"github.com/AdamIsrael/ghost/internal/agent"
	"github.com/AdamIsrael/ghost/internal/config"
	"github.com/AdamIsrael/ghost/internal/github"
	"github.com/AdamIsrael/ghost/internal/store"
)

func TestPostPending(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	waitFor(t, "ready", func() bool { return h.state(1) == store.Ready })
	if err := h.e.PostPending(context.Background(), "o/r", 1); err != nil {
		t.Fatal(err)
	}
	if h.state(1) != store.Posted || h.postCount() != 1 {
		t.Fatalf("state %s posts %d", h.state(1), h.postCount())
	}
	p := h.postAt(0)
	if p.CommitID != "sha1" || p.Event != "REQUEST_CHANGES" || !strings.HasPrefix(p.Body, "Needs a nil check.") || p.Body != "Needs a nil check.\n"+marker(1) {
		t.Errorf("post = %+v", p)
	}
	if len(p.Comments) != 1 || p.Comments[0].Path != "a.go" || p.Comments[0].Line != 3 || p.Comments[0].Body != "**Blocking:** nil deref" {
		t.Errorf("comments = %+v", p.Comments)
	}
	if got := kinds(h.e.PRState("o/r", 1).Audit); !strings.HasSuffix(got, ",posted") {
		t.Errorf("audit = %s", got)
	}
}

func TestPostPendingRequiresReadyReview(t *testing.T) {
	h := newHarness(t, nil)
	if err := h.e.PostPending(context.Background(), "o/r", 1); err == nil {
		t.Error("want error when nothing is pending")
	}
}

func TestPostFailureKeepsReady(t *testing.T) {
	h := newHarness(t, nil)
	h.postFn = func(github.ReviewPost) (github.PostResult, error) {
		return github.PostResult{}, &api.HTTPError{StatusCode: 422, Message: "Validation Failed"}
	}
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	waitFor(t, "ready", func() bool { return h.state(1) == store.Ready })
	if err := h.e.PostPending(context.Background(), "o/r", 1); err == nil {
		t.Fatal("want post error")
	}
	if h.state(1) != store.Ready || !strings.Contains(kinds(h.e.PRState("o/r", 1).Audit), "post failed") {
		t.Fatalf("state %s", h.state(1))
	}
	h.mu.Lock()
	h.postFn = nil
	h.mu.Unlock()
	if err := h.e.PostPending(context.Background(), "o/r", 1); err != nil || h.state(1) != store.Posted {
		t.Fatalf("retry: %v state %s", err, h.state(1))
	}
}

func TestPostAuditMentionsFallbacks(t *testing.T) {
	h := newHarness(t, nil)
	h.postFn = func(github.ReviewPost) (github.PostResult, error) {
		return github.PostResult{Folded: true, Downgraded: true}, nil
	}
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	waitFor(t, "ready", func() bool { return h.state(1) == store.Ready })
	h.e.PostPending(context.Background(), "o/r", 1)
	evs := h.e.PRState("o/r", 1).Audit
	msg := evs[len(evs)-1].Message
	if !strings.Contains(msg, "folded") || !strings.Contains(msg, "as a comment") {
		t.Errorf("posted audit = %q", msg)
	}
}

func TestAutoModePostsImmediately(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.PostMode = "auto" })
	h.rev.res.Verdict = "approve"
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	waitFor(t, "posted", func() bool { return h.state(1) == store.Posted })
	if h.postAt(0).Event != "COMMENT" {
		t.Errorf("approve verdict must post as COMMENT until M5, got %s", h.postAt(0).Event)
	}
}

func TestAutoModeNeverPostsBlocked(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.PostMode = "auto" })
	h.rev.res.Comments[0].Body = "key AKIA" + strings.Repeat("Q", 16)
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	waitFor(t, "blocked", func() bool { return h.state(1) == store.Blocked })
	if h.postCount() != 0 {
		t.Fatal("blocked review was posted")
	}
	if err := h.e.PostPending(context.Background(), "o/r", 1); err == nil || h.postCount() != 0 {
		t.Fatal("blocked review must not be postable")
	}
}

func TestRereview(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	waitFor(t, "ready", func() bool { return h.state(1) == store.Ready })
	h.rev.release = make(chan struct{})
	if err := h.e.Rereview(ghPR(1, "sha1")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "second review running", func() bool { return h.rev.count() == 2 })
	if err := h.e.Rereview(ghPR(1, "sha1")); err == nil {
		t.Error("re-review while one is running should fail")
	}
	close(h.rev.release)
	waitFor(t, "second review ready", func() bool { return h.state(1) == store.Ready && h.rev.count() == 2 })
	found := false
	for _, ev := range h.e.PRState("o/r", 1).Audit {
		found = found || strings.Contains(ev.Message, "re-review requested")
	}
	if !found {
		t.Error("audit missing re-review")
	}
}

func TestPostPendingTwiceConcurrentlyPostsOnce(t *testing.T) {
	h := newHarness(t, nil)
	release := make(chan struct{})
	h.postFn = func(github.ReviewPost) (github.PostResult, error) { <-release; return github.PostResult{}, nil }
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	h.waitAudit(t, 1, "ready to post")
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) { defer wg.Done(); errs[i] = h.e.PostPending(context.Background(), "o/r", 1) }(i)
	}
	waitFor(t, "one post in flight", func() bool { return h.postCount() == 1 })
	close(release)
	wg.Wait()
	if h.postCount() != 1 || (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("posts %d errs %v", h.postCount(), errs)
	}
	if h.state(1) != store.Posted {
		t.Errorf("state = %s", h.state(1))
	}
}

func TestUncertainPostChecksGitHubBeforeRetry(t *testing.T) {
	h := newHarness(t, nil)
	h.postFn = func(github.ReviewPost) (github.PostResult, error) {
		return github.PostResult{}, errors.New("context deadline exceeded")
	}
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	h.waitAudit(t, 1, "ready to post")
	if err := h.e.PostPending(context.Background(), "o/r", 1); err == nil {
		t.Fatal("want error")
	}
	if h.state(1) != store.PostUnknown {
		t.Fatalf("transport error should leave the post unknown, got %s", h.state(1))
	}
	h.mu.Lock()
	h.onGH = true // it did reach GitHub
	h.postFn = nil
	h.mu.Unlock()
	if err := h.e.PostPending(context.Background(), "o/r", 1); err != nil {
		t.Fatal(err)
	}
	if h.state(1) != store.Posted || h.postCount() != 1 {
		t.Fatalf("must not re-post a review GitHub already has: state %s posts %d", h.state(1), h.postCount())
	}
}

func TestUncertainPostRetriesWhenNotOnGitHub(t *testing.T) {
	h := newHarness(t, nil)
	h.postFn = func(github.ReviewPost) (github.PostResult, error) {
		return github.PostResult{}, errors.New("connection reset")
	}
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	h.waitAudit(t, 1, "ready to post")
	h.e.PostPending(context.Background(), "o/r", 1)
	h.mu.Lock()
	h.postFn = nil
	h.mu.Unlock()
	if err := h.e.PostPending(context.Background(), "o/r", 1); err != nil || h.state(1) != store.Posted || h.postCount() != 2 {
		t.Fatalf("err %v state %s posts %d", err, h.state(1), h.postCount())
	}
}

func TestRereviewTwiceConcurrentlyQueuesOnce(t *testing.T) {
	h := newHarness(t, nil)
	h.e.TogglePause() // nothing runs; reviews stay queued
	h.start()
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func(i int) { defer wg.Done(); errs[i] = h.e.Rereview(ghPR(1, "sha1")) }(i)
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		}
	}
	if q, _ := h.st.CountState(store.Queued); ok != 1 || q != 1 {
		t.Fatalf("successful rereviews %d, queued %d; want 1 and 1", ok, q)
	}
}

func TestPostCustomFooter(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.ReviewFooter = "<sub>{{.Agent}} ({{.Model}}) · {{.Repo}}#{{.Number}} · {{.HeadSHA}}</sub>"
		c.Agents["claude"] = config.Agent{Kind: "claude", Model: "m1", Prompt: "x"}
	})
	h.heads[1] = "0123456789"
	h.start()
	h.poll("Team", ghPR(1, "0123456789"))
	waitFor(t, "ready", func() bool { return h.state(1) == store.Ready })
	if err := h.e.PostPending(context.Background(), "o/r", 1); err != nil {
		t.Fatal(err)
	}
	want := "Needs a nil check.\n\n<sub>claude (m1) · o/r#1 · 0123456</sub>\n" + marker(1)
	if got := h.postAt(0).Body; got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

const aGoDiff = `diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -1,4 +1,5 @@
 package a
+// new
 func A() {
 }
 
`

func TestCommentsOutsideDiffAreListedInBody(t *testing.T) {
	h := newHarness(t, nil)
	h.diff = aGoDiff
	h.rev.res.Comments = []agent.InlineComment{
		{Path: "a.go", Line: 3, Body: "in the diff", Severity: "nit"},
		{Path: "a.go", Line: 50, Body: "outside it", Severity: "blocking"},
	}
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	h.waitAudit(t, 1, "ready to post")
	if err := h.e.PostPending(context.Background(), "o/r", 1); err != nil {
		t.Fatal(err)
	}
	p := h.postAt(0)
	if len(p.Comments) != 1 || p.Comments[0].Line != 3 || len(p.Unattached) != 1 || p.Unattached[0].Line != 50 {
		t.Fatalf("inline %+v unattached %+v", p.Comments, p.Unattached)
	}
	// Ghost's nit threads are recognised by this label (see OwnNit).
	if got := p.Comments[0].Body; got != github.NitPrefix+"in the diff" {
		t.Errorf("nit body = %q", got)
	}
	evs := h.e.PRState("o/r", 1).Audit
	if msg := evs[len(evs)-1].Message; !strings.Contains(msg, "1 inline comments") || !strings.Contains(msg, "1 outside the diff") {
		t.Errorf("posted audit = %q", msg)
	}
}

func TestAgentCannotForceOutsideDiff(t *testing.T) {
	h := newHarness(t, nil)
	h.diff = aGoDiff
	h.rev.res.Comments = []agent.InlineComment{{Path: "a.go", Line: 3, Body: "x", Severity: "nit", OutsideDiff: true}}
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	h.waitAudit(t, 1, "ready to post")
	h.e.PostPending(context.Background(), "o/r", 1)
	if p := h.postAt(0); len(p.Comments) != 1 || len(p.Unattached) != 0 {
		t.Errorf("Ghost's own diff check must decide: inline %d unattached %d", len(p.Comments), len(p.Unattached))
	}
}

func TestUnreadableDiffKeepsCommentsInline(t *testing.T) {
	h := newHarness(t, nil) // h.diff == "": the diff can't be read
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	h.waitAudit(t, 1, "ready to post")
	h.e.PostPending(context.Background(), "o/r", 1)
	if p := h.postAt(0); len(p.Comments) != 1 || len(p.Unattached) != 0 {
		t.Errorf("without a diff, comments stay inline (GitHub decides): inline %d unattached %d", len(p.Comments), len(p.Unattached))
	}
}

func TestFoldReasonIsAudited(t *testing.T) {
	h := newHarness(t, nil)
	h.postFn = func(github.ReviewPost) (github.PostResult, error) {
		return github.PostResult{Folded: true, FoldReason: "Pull request review thread line must be part of the diff"}, nil
	}
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	h.waitAudit(t, 1, "ready to post")
	h.e.PostPending(context.Background(), "o/r", 1)
	evs := h.e.PRState("o/r", 1).Audit
	if msg := evs[len(evs)-1].Message; !strings.Contains(msg, "GitHub: Pull request review thread line must be part of the diff") {
		t.Errorf("posted audit = %q", msg)
	}
}

func transientHarness(t *testing.T, fails int) *harness {
	h := newHarness(t, nil)
	h.e.postRetryDelays = []time.Duration{0, 0}
	n := 0
	h.postFn = func(github.ReviewPost) (github.PostResult, error) {
		n++
		if n <= fails {
			return github.PostResult{}, &api.HTTPError{StatusCode: 502, Message: "Bad Gateway"}
		}
		return github.PostResult{}, nil
	}
	return h
}

func TestTransientPostIsRetried(t *testing.T) {
	h := transientHarness(t, 1)
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	h.waitAudit(t, 1, "ready to post")
	if err := h.e.PostPending(context.Background(), "o/r", 1); err != nil {
		t.Fatal(err)
	}
	if h.state(1) != store.Posted || h.postCount() != 2 || h.hasRevCallCount() != 1 {
		t.Errorf("state %s posts %d marker checks %d", h.state(1), h.postCount(), h.hasRevCallCount())
	}
}

func TestTransientPostThatReachedGitHubIsNotReposted(t *testing.T) {
	h := transientHarness(t, 1)
	h.onGH = true // the 502 hid a review GitHub did create
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	h.waitAudit(t, 1, "ready to post")
	if err := h.e.PostPending(context.Background(), "o/r", 1); err != nil {
		t.Fatal(err)
	}
	if h.state(1) != store.Posted || h.postCount() != 1 {
		t.Errorf("state %s posts %d; must not post twice", h.state(1), h.postCount())
	}
}

func TestTransientPostGivesUp(t *testing.T) {
	h := transientHarness(t, 100)
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	h.waitAudit(t, 1, "ready to post")
	if err := h.e.PostPending(context.Background(), "o/r", 1); err == nil {
		t.Fatal("want an error after the retries")
	}
	if h.state(1) != store.PostUnknown || h.postCount() != 3 {
		t.Errorf("state %s posts %d; want post-unknown after 3 attempts", h.state(1), h.postCount())
	}
}

func TestClientErrorIsNotRetried(t *testing.T) {
	h := newHarness(t, nil)
	h.e.postRetryDelays = []time.Duration{0, 0}
	h.postFn = func(github.ReviewPost) (github.PostResult, error) {
		return github.PostResult{}, &api.HTTPError{StatusCode: 422, Message: "Validation Failed"}
	}
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	h.waitAudit(t, 1, "ready to post")
	h.e.PostPending(context.Background(), "o/r", 1)
	if h.postCount() != 1 || h.state(1) != store.Ready {
		t.Errorf("posts %d state %s", h.postCount(), h.state(1))
	}
}

func TestTransientPostFoundOnGitHubSaysSo(t *testing.T) {
	h := transientHarness(t, 1)
	h.onGH = true
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	h.waitAudit(t, 1, "ready to post")
	h.e.PostPending(context.Background(), "o/r", 1)
	evs := h.e.PRState("o/r", 1).Audit
	if msg := evs[len(evs)-1].Message; !strings.Contains(msg, "found on GitHub after a failed response") {
		t.Errorf("posted audit = %q", msg)
	}
}

func TestDiffIsReadBeforeTheAgentRuns(t *testing.T) {
	h := newHarness(t, nil)
	h.diff = aGoDiff
	h.rev.res.Comments = []agent.InlineComment{{Path: "a.go", Line: 3, Body: "x", Severity: "nit"}}
	h.rev.during = func() { // the agent (somehow) empties the diff file
		h.mu.Lock()
		p := h.diffPath
		h.mu.Unlock()
		os.WriteFile(p, nil, 0o600)
	}
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	h.waitAudit(t, 1, "ready to post")
	h.e.PostPending(context.Background(), "o/r", 1)
	if p := h.postAt(0); len(p.Comments) != 1 || len(p.Unattached) != 0 {
		t.Errorf("the diff read after the agent ran: inline %d unattached %d", len(p.Comments), len(p.Unattached))
	}
}

func TestReviewNowUsesTheGivenAgent(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.Agents["sec"] = config.Agent{Kind: "claude", Prompt: "Review {{.Repo}}"}
	})
	h.start()
	if err := h.e.ReviewNow(ghPR(1, "sha1"), "sec"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "queued", func() bool { return h.state(1) != "" })
	r, _ := h.st.LatestReview("o/r", 1)
	if r.Agent != "sec" {
		t.Errorf("agent = %q, want sec", r.Agent)
	}
	h.waitAudit(t, 1, "queued")
	if a := h.e.PRState("o/r", 1).Audit; !strings.Contains(a[0].Message, "review requested") {
		t.Errorf("queued audit = %q", a[0].Message)
	}
}

func TestReviewNowDefaultsToTheDefaultAgent(t *testing.T) {
	h := newHarness(t, nil)
	h.start()
	if err := h.e.ReviewNow(ghPR(1, "sha1"), ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "queued", func() bool { return h.state(1) != "" })
	if r, _ := h.st.LatestReview("o/r", 1); r.Agent != "claude" {
		t.Errorf("agent = %q, want the default (claude)", r.Agent)
	}
}

func TestReviewNowRejectsUnknownAgent(t *testing.T) {
	h := newHarness(t, nil)
	if err := h.e.ReviewNow(ghPR(1, "sha1"), "nope"); err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Errorf("err = %v", err)
	}
}

// GitHub #9: a queued review says why it hasn't started.
func TestQueuedReviewSaysWhyItWaits(t *testing.T) {
	waiting := func(h *harness, n int) string { return h.e.PRState("o/r", n).Waiting }

	t.Run("paused", func(t *testing.T) {
		h := newHarness(t, nil)
		h.start()
		h.e.TogglePause()
		h.poll("Watch", ghPR(1, "sha1"))
		if err := h.e.Rereview(ghPR(1, "sha1")); err != nil {
			t.Fatal(err)
		}
		if w := waiting(h, 1); !strings.Contains(w, "paused") || !strings.Contains(w, "press p") {
			t.Errorf("waiting = %q, want the pause and how to resume", w)
		}
		h.e.TogglePause()
		waitFor(t, "ready", func() bool { return h.state(1) == store.Ready })
		if w := waiting(h, 1); w != "" {
			t.Errorf("finished review still waiting: %q", w)
		}
	})

	t.Run("budget", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.MaxDailyCostUSD, c.MaxCostPerReviewUSD = 1, 1.5 })
		h.start()
		if err := h.e.Rereview(ghPR(1, "sha1")); err != nil {
			t.Fatal(err)
		}
		if w := waiting(h, 1); !strings.Contains(w, "budget") || !strings.Contains(w, "$1.00") {
			t.Errorf("waiting = %q, want the budget", w)
		}
	})

	t.Run("slots", func(t *testing.T) {
		h := newHarness(t, func(c *config.Config) { c.MaxConcurrentReviews = 1 })
		h.rev.release = make(chan struct{})
		h.start()
		h.poll("Watch", ghPR(1, "sha1"), ghPR(2, "sha2"))
		if err := h.e.Rereview(ghPR(1, "sha1")); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "first review running", func() bool { return h.rev.count() == 1 })
		if err := h.e.Rereview(ghPR(2, "sha2")); err != nil {
			t.Fatal(err)
		}
		if w := waiting(h, 2); !strings.Contains(w, "max_concurrent_reviews") {
			t.Errorf("waiting = %q, want the concurrency limit", w)
		}
		close(h.rev.release)
		waitFor(t, "both ready", func() bool { return h.state(1) == store.Ready && h.state(2) == store.Ready })
	})

	t.Run("free", func(t *testing.T) {
		h := newHarness(t, nil) // not started, so nothing claims it
		if err := h.e.Rereview(ghPR(1, "sha1")); err != nil {
			t.Fatal(err)
		}
		if w := waiting(h, 1); w != "" {
			t.Errorf("waiting = %q, want none when a worker can take it", w)
		}
	})
}

func TestReplyText(t *testing.T) {
	mk := func(status, reason string, mine bool) ThreadRating {
		return ThreadRating{ID: "X", Status: status, Reason: reason, Mine: mine}
	}
	cases := []struct {
		name string
		t    ThreadRating
		want string
	}{
		{"confirm", mk(agent.StillThere, "r", false), "I've also confirmed this issue.\n<!-- ghost-thread-reply:X -->"},
		{"confirm own thread", mk(agent.StillThere, "r", true), ""},
		{"fixed", mk(agent.LooksFixed, "nil check added", true), "This looks fixed as of abc1234: nil check added\n<!-- ghost-thread-reply:X -->"},
		{"not an issue", mk(agent.NotAnIssue, "r", false), ""},
	}
	for _, c := range cases {
		if got := replyText(c.t, "abc1234def"); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

type replyRec struct {
	commentID int64
	body      string
}

// replyHarness rates thread TH_a (comment 101) with status/reason, and
// records replies. fetch returns the threads GetThreads reports on each call.
func replyHarness(t *testing.T, status, reason string, fetch func(call int) ([]github.ReviewThread, error)) (*harness, *[]replyRec, *sync.Mutex) {
	h := newHarness(t, nil)
	var mu sync.Mutex
	var replies []replyRec
	calls := 0
	h.e.d.GetThreads = func(context.Context, string, int) ([]github.ReviewThread, bool, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		ts, err := fetch(n)
		return ts, false, err
	}
	h.e.d.ReplyToThread = func(_ context.Context, _ string, _ int, id int64, body string) error {
		mu.Lock()
		defer mu.Unlock()
		replies = append(replies, replyRec{id, body})
		return nil
	}
	h.rev.res = agent.ReviewResult{Verdict: agent.Comment, Summary: "ok", CostUSD: 0.1,
		Threads: []agent.ThreadVerdict{{Key: "T1", Severity: "nit", Status: status, Reason: reason}}}
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	waitFor(t, "ready", func() bool { return h.state(1) == store.Ready })
	return h, &replies, &mu
}

// oneThread is someone else's thread (a still_there reply is allowed on it).
func oneThread() []github.ReviewThread {
	ts := twoThreads()[:1]
	ts[0].Comments = []github.ThreadComment{{Author: "alice", Body: "nil deref"}}
	return ts
}

func TestPostRepliesOncePerThread(t *testing.T) {
	marked := oneThread()
	marked[0].Comments = append(append([]github.ThreadComment{}, marked[0].Comments...),
		github.ThreadComment{Author: "me", Body: "I've also confirmed this issue.\n<!-- ghost-thread-reply:TH_a -->", Mine: true})
	h, replies, mu := replyHarness(t, agent.StillThere, "yes", func(n int) ([]github.ReviewThread, error) {
		if n <= 2 { // review run, first post
			return oneThread(), nil
		}
		return marked, nil
	})
	if err := h.e.PostPending(context.Background(), "o/r", 1); err != nil {
		t.Fatal(err)
	}
	// A second review of the same thread, posted after the marker appeared.
	r, _ := h.st.LatestReview("o/r", 1)
	r2 := *r
	r2.State = store.Ready
	h.e.save(&r2)
	if err := h.e.post(context.Background(), &r2); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*replies) != 1 || (*replies)[0].commentID != 101 {
		t.Errorf("replies = %+v, want exactly one to comment 101", *replies)
	}
}

func TestPostRepliesSkipsResolved(t *testing.T) {
	h, replies, mu := replyHarness(t, agent.StillThere, "yes", func(n int) ([]github.ReviewThread, error) {
		if n == 1 {
			return oneThread(), nil
		}
		return nil, nil // resolved by the time we post
	})
	if err := h.e.PostPending(context.Background(), "o/r", 1); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*replies) != 0 {
		t.Errorf("replied to a resolved thread: %+v", *replies)
	}
}

// A thread longer than the comments Ghost reads may hold Ghost's earlier
// reply out of sight, so Ghost doesn't reply rather than risk a second one.
func TestPostRepliesSkipsThreadWithUnreadComments(t *testing.T) {
	long := func(int) ([]github.ReviewThread, error) {
		ts := oneThread()
		ts[0].CommentsTruncated = true
		return ts, nil
	}
	h, replies, mu := replyHarness(t, agent.StillThere, "yes", long)
	if err := h.e.PostPending(context.Background(), "o/r", 1); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	n := len(*replies)
	mu.Unlock()
	if n != 0 {
		t.Errorf("replied to a thread with unread comments: %+v", *replies)
	}
	if h.state(1) != store.Posted {
		t.Errorf("state = %s, want posted", h.state(1))
	}
	if h.auditCount(1, "reply skipped") != 1 {
		t.Errorf("want one 'reply skipped' audit entry")
	}
}

func TestPostRepliesSkipsSecret(t *testing.T) {
	h, replies, mu := replyHarness(t, agent.LooksFixed, "key AKIA"+strings.Repeat("Q", 16),
		func(int) ([]github.ReviewThread, error) { return oneThread(), nil })
	if err := h.e.PostPending(context.Background(), "o/r", 1); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	n := len(*replies)
	mu.Unlock()
	if n != 0 {
		t.Errorf("secret reply was sent: %+v", *replies)
	}
	if h.state(1) != store.Posted {
		t.Errorf("state = %s, want posted", h.state(1))
	}
	if h.auditCount(1, "reply skipped") != 1 {
		t.Errorf("want one 'reply skipped' audit entry")
	}
}

func TestReplyFailureDoesNotFailReview(t *testing.T) {
	h, _, _ := replyHarness(t, agent.StillThere, "yes", func(int) ([]github.ReviewThread, error) { return oneThread(), nil })
	h.e.d.ReplyToThread = func(context.Context, string, int, int64, string) error { return errors.New("boom") }
	if err := h.e.PostPending(context.Background(), "o/r", 1); err != nil {
		t.Fatal(err)
	}
	if h.state(1) != store.Posted {
		t.Errorf("state = %s, want posted", h.state(1))
	}
	if h.auditCount(1, "reply failed") != 1 {
		t.Errorf("want one 'reply failed' audit entry")
	}
	r, _ := h.st.LatestReview("o/r", 1)
	if strings.Contains(r.Threads, `"replied":true`) {
		t.Errorf("Replied set despite failure: %s", r.Threads)
	}
}

func TestPostRepliesSetsReplied(t *testing.T) {
	h, replies, mu := replyHarness(t, agent.StillThere, "yes", func(int) ([]github.ReviewThread, error) { return oneThread(), nil })
	if err := h.e.PostPending(context.Background(), "o/r", 1); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	n := len(*replies)
	mu.Unlock()
	r, _ := h.st.LatestReview("o/r", 1)
	if n != 1 || !strings.Contains(r.Threads, `"replied":true`) {
		t.Errorf("replies=%d threads=%s", n, r.Threads)
	}
}

func TestPostRepliesRefetchFailureSendsNothing(t *testing.T) {
	h, replies, mu := replyHarness(t, agent.StillThere, "yes", func(n int) ([]github.ReviewThread, error) {
		if n == 1 {
			return oneThread(), nil
		}
		return nil, errors.New("down")
	})
	if err := h.e.PostPending(context.Background(), "o/r", 1); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*replies) != 0 || h.state(1) != store.Posted || h.auditCount(1, "reply failed") != 1 {
		t.Errorf("replies=%+v state=%s", *replies, h.state(1))
	}
}
