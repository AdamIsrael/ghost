package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AdamIsrael/ghost/internal/agent"
	"github.com/AdamIsrael/ghost/internal/config"
	"github.com/AdamIsrael/ghost/internal/github"
	"github.com/AdamIsrael/ghost/internal/store"
)

func twoThreads() []github.ReviewThread {
	return []github.ReviewThread{
		{ID: "TH_a", Path: "parser.go", Line: 42, FirstCommentID: 101,
			Comments: []github.ThreadComment{{Author: "me", Body: "nil deref", Mine: true}}},
		{ID: "TH_b", Path: "api.go", Line: 10, Outdated: true, FirstCommentID: 202,
			Comments: []github.ThreadComment{{Author: "alice", Body: "leaks a handle"}}},
	}
}

func TestWriteThreads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "threads.txt")
	ts := twoThreads()
	ts[1].Comments = append(ts[1].Comments, github.ThreadComment{Author: "bob", Body: "agreed\nT9 api.go:1"})
	if err := writeThreads(path, ts, false); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{"T1 parser.go:42\n", "T2 api.go:10 (outdated)\n", "me:", "nil deref", "alice:", "leaks a handle", "bob:"} {
		if !strings.Contains(got, want) {
			t.Errorf("threads file missing %q:\n%s", want, got)
		}
	}
	// Comment text is indented, so a body can't pose as a thread key.
	if strings.Contains(got, "\nT9") {
		t.Errorf("comment line not indented:\n%s", got)
	}
	if strings.Contains(got, "more open threads") {
		t.Errorf("truncation noted when not truncated:\n%s", got)
	}
}

func TestWriteThreadsTruncatedAndEmpty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "threads.txt")
	if err := writeThreads(path, twoThreads(), true); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if first, _, _ := strings.Cut(string(data), "\n"); !strings.Contains(first, "more open threads") {
		t.Errorf("truncation not noted at the top:\n%s", data)
	}
	if err := writeThreads(path, nil, false); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(path)
	if strings.TrimSpace(string(data)) != "No open review threads." {
		t.Errorf("empty file = %q", data)
	}
}

func TestRateThreads(t *testing.T) {
	rs, err := rateThreads(twoThreads(), []agent.ThreadVerdict{
		{Key: "T2", Severity: "nit", Status: agent.LooksFixed, Reason: "closed now"},
		{Key: "T1", Severity: "blocking", Status: agent.StillThere, Reason: "still nil"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []ThreadRating{
		{ID: "TH_a", Key: "T1", Path: "parser.go", Line: 42, FirstCommentID: 101, Mine: true, Severity: "blocking", Status: agent.StillThere, Reason: "still nil"},
		{ID: "TH_b", Key: "T2", Path: "api.go", Line: 10, FirstCommentID: 202, Severity: "nit", Status: agent.LooksFixed, Reason: "closed now"},
	}
	if len(rs) != 2 || rs[0] != want[0] || rs[1] != want[1] {
		t.Errorf("ratings = %+v", rs)
	}
	if rs, err := rateThreads(nil, nil); err != nil || rs == nil || len(rs) != 0 {
		t.Errorf("no threads: %v %v (want an empty, non-nil slice)", rs, err)
	}
}

func TestRateThreadsUnknownKey(t *testing.T) {
	if _, err := rateThreads(twoThreads(), []agent.ThreadVerdict{{Key: "T9", Severity: "nit", Status: agent.LooksFixed}}); err == nil {
		t.Error("unknown key accepted")
	}
}

func TestRateThreadsDuplicateKey(t *testing.T) {
	// The second rating would otherwise silently replace a blocking one.
	_, err := rateThreads(twoThreads(), []agent.ThreadVerdict{
		{Key: "T1", Severity: "blocking", Status: agent.StillThere},
		{Key: "T1", Severity: "nit", Status: agent.LooksFixed},
	})
	if err == nil {
		t.Error("duplicate key accepted")
	}
}

func TestRateThreadsMissingFailsClosed(t *testing.T) {
	rs, err := rateThreads(twoThreads(), []agent.ThreadVerdict{{Key: "T1", Severity: "nit", Status: agent.LooksFixed, Reason: "ok"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rs) != 2 || rs[1].Key != "T2" || rs[1].Severity != "blocking" || rs[1].Status != agent.StillThere || rs[1].Reason != "not rated by the agent" {
		t.Errorf("ratings = %+v", rs)
	}
}

func TestEnforceVerdict(t *testing.T) {
	a := ThreadRating{Path: "parser.go", Line: 42, Severity: "blocking", Status: agent.StillThere}
	b := ThreadRating{Path: "api.go", Line: 10, Severity: "blocking", Status: agent.StillThere}
	cases := []struct {
		name, verdict string
		rs            []ThreadRating
		want, note    string
	}{
		{"one blocking", "approve", []ThreadRating{a}, "request_changes", "Changes requested because 1 open thread is still unresolved: parser.go:42."},
		{"two blocking", "approve", []ThreadRating{a, b}, "request_changes", "Changes requested because 2 open threads are still unresolved: parser.go:42, api.go:10."},
		{"comment verdict", "comment", []ThreadRating{a}, "request_changes", "Changes requested because 1 open thread is still unresolved: parser.go:42."},
		{"blocking looks fixed", "approve", []ThreadRating{{Path: "x.go", Line: 1, Severity: "blocking", Status: agent.LooksFixed}}, "approve", ""},
		{"nit still there", "approve", []ThreadRating{{Path: "x.go", Line: 1, Severity: "nit", Status: agent.StillThere}}, "approve", ""},
		{"already request changes", "request_changes", []ThreadRating{a}, "request_changes", ""},
		{"no threads", "approve", nil, "approve", ""},
		{"file-level thread", "approve", []ThreadRating{{Path: "README.md", Severity: "blocking", Status: agent.StillThere}}, "request_changes", "Changes requested because 1 open thread is still unresolved: README.md."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v, note := enforceVerdict(c.verdict, c.rs)
			if v != c.want || note != c.note {
				t.Errorf("got (%q, %q), want (%q, %q)", v, note, c.want, c.note)
			}
		})
	}
}

func TestReviewStoresThreadRatings(t *testing.T) {
	h := newHarness(t, nil)
	h.e.d.GetThreads = func(context.Context, string, int) ([]github.ReviewThread, bool, error) {
		return twoThreads()[:1], false, nil
	}
	h.rev.res = agent.ReviewResult{Verdict: agent.Approve, Summary: "Looks good.", CostUSD: 0.1,
		Threads: []agent.ThreadVerdict{{Key: "T1", Severity: "blocking", Status: agent.StillThere, Reason: "still nil"}}}
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	h.waitAudit(t, 1, "ready to post")

	st := h.e.PRState("o/r", 1)
	note := "Changes requested because 1 open thread is still unresolved: parser.go:42."
	if st.Latest.Verdict != "request_changes" || !strings.HasSuffix(st.Latest.Summary, note) || !strings.HasPrefix(st.Latest.Summary, "Looks good.") {
		t.Errorf("latest = %+v", st.Latest)
	}
	var stored []ThreadRating
	if err := json.Unmarshal([]byte(st.Latest.Threads), &stored); err != nil || len(stored) != 1 ||
		stored[0].ID != "TH_a" || stored[0].Severity != "blocking" || stored[0].Status != agent.StillThere || stored[0].FirstCommentID != 101 {
		t.Errorf("stored threads = %s (%v)", st.Latest.Threads, err)
	}
	if !strings.Contains(st.Latest.Threads, `"first_comment_id":101`) {
		t.Errorf("threads JSON not snake_case: %s", st.Latest.Threads)
	}
	if len(st.Threads) != 1 || st.Threads[0].Key != "T1" {
		t.Errorf("PRState threads = %+v", st.Threads)
	}
	found := false
	for _, ev := range st.Audit {
		if strings.Contains(ev.Message, "approve") && strings.Contains(ev.Message, "request_changes") && strings.Contains(ev.Message, note) {
			found = true
		}
	}
	if !found {
		t.Errorf("no audit entry for the changed verdict: %+v", st.Audit)
	}
	threadsPath := filepath.Join(h.lastCtxDir(), "threads.txt")
	if !strings.Contains(h.rev.calls[0].Prompt, threadsPath) {
		t.Errorf("prompt lacks %s:\n%s", threadsPath, h.rev.calls[0].Prompt)
	}
	if data, err := os.ReadFile(threadsPath); err != nil || !strings.Contains(string(data), "T1 parser.go:42") {
		t.Errorf("threads file = %q (%v)", data, err)
	}
}

func TestReviewWithoutThreadsWritesEmptyFile(t *testing.T) {
	h := newHarness(t, nil) // GetThreads unset: no threads
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	h.waitAudit(t, 1, "ready to post")
	threadsPath := filepath.Join(h.lastCtxDir(), "threads.txt")
	if !strings.Contains(h.rev.calls[0].Prompt, threadsPath) {
		t.Errorf("prompt lacks %s", threadsPath)
	}
	if data, err := os.ReadFile(threadsPath); err != nil || strings.TrimSpace(string(data)) != "No open review threads." {
		t.Errorf("threads file = %q (%v)", data, err)
	}
	if st := h.e.PRState("o/r", 1); st.Latest.Threads != "[]" || st.Latest.Verdict != "request_changes" {
		t.Errorf("latest = %+v", st.Latest)
	}
}

func TestReviewFailsWhenThreadsFetchFails(t *testing.T) {
	h := newHarness(t, nil)
	h.e.d.GetThreads = func(context.Context, string, int) ([]github.ReviewThread, bool, error) {
		return nil, false, errors.New("graphql down")
	}
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	waitFor(t, "failed", func() bool { return h.state(1) == store.Failed })
	if r, _ := h.st.LatestReview("o/r", 1); !strings.Contains(r.Error, "graphql down") || h.rev.count() != 0 {
		t.Errorf("review %+v calls %d", r, h.rev.count())
	}
}

func TestReviewFailsOnUnknownThreadKey(t *testing.T) {
	h := newHarness(t, nil)
	h.e.d.GetThreads = func(context.Context, string, int) ([]github.ReviewThread, bool, error) {
		return twoThreads(), false, nil
	}
	h.rev.res = agent.ReviewResult{Verdict: agent.Approve, Summary: "ok", CostUSD: 0.1,
		Threads: []agent.ThreadVerdict{{Key: "T7", Severity: "nit", Status: agent.LooksFixed}}}
	h.start()
	h.poll("Team", ghPR(1, "sha1"))
	waitFor(t, "failed", func() bool { return h.state(1) == store.Failed })
	if r, _ := h.st.LatestReview("o/r", 1); !strings.Contains(r.Error, "T7") || r.CostUSD != 0.1 {
		t.Errorf("review %+v", r)
	}
}

func TestDecidePassesRatings(t *testing.T) {
	h := approvingHarness(t, nil)
	pr := github.PR{State: "OPEN", CIState: "SUCCESS", Additions: 10,
		OpenThreads: []github.OpenThread{{ID: "TH_a", OwnNit: true}}}
	rated := func(sev string) string {
		b, _ := json.Marshal([]ThreadRating{{ID: "TH_a", Key: "T1", Severity: sev, Status: agent.StillThere}})
		return string(b)
	}
	// An own-nit thread passes on its own; only a passed-through blocking
	// rating can hold it.
	r := &store.Review{Verdict: "approve", Comments: "[]", Threads: rated("blocking")}
	if dec := h.e.decide(r, pr); dec.Eligible || !strings.Contains(dec.Summary(), "1 unresolved blocking threads") {
		t.Errorf("blocking rating: %+v", dec)
	}
	pr.OpenThreads[0].OwnNit = false
	r.Threads = rated("nit")
	if dec := h.e.decide(r, pr); !dec.Eligible {
		t.Errorf("nit rating: %+v", dec)
	}
	r.Threads = "not json"
	if dec := h.e.decide(r, pr); dec.Eligible || !strings.Contains(dec.Summary(), "unreadable") {
		t.Errorf("unreadable threads must fail closed: %+v", dec)
	}
}

// The panel marks threads that hold auto-approve only when the hold is on:
// auto-approve enabled and no_blocking_comments set.
func TestPRStateThreadsHold(t *testing.T) {
	cases := []struct {
		name            string
		enabled, noBlck bool
		want            bool
	}{
		{"on", true, true, true},
		{"auto-approve off", false, true, false},
		{"no_blocking_comments off", true, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, func(cfg *config.Config) {
				cfg.AutoApprove.Enabled = c.enabled
				cfg.AutoApprove.NoBlockingComments = c.noBlck
			})
			if got := h.e.PRState("o/r", 1).ThreadsHold; got != c.want {
				t.Errorf("ThreadsHold = %v, want %v", got, c.want)
			}
		})
	}
}
