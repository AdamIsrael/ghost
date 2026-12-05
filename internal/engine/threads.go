package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/AdamIsrael/ghost/internal/agent"
	"github.com/AdamIsrael/ghost/internal/github"
	"github.com/AdamIsrael/ghost/internal/secrets"
	"github.com/AdamIsrael/ghost/internal/store"
)

// ThreadRating is the agent's rating of one open review thread, joined to
// the thread it rates. It is stored on the review as JSON.
type ThreadRating struct {
	ID             string `json:"id"`  // GitHub's thread ID
	Key            string `json:"key"` // T1, T2, … as in the threads file
	Path           string `json:"path"`
	Line           int    `json:"line"`
	FirstCommentID int64  `json:"first_comment_id"`
	Mine           bool   `json:"mine"` // the thread's first comment is the viewer's
	Severity       string `json:"severity"`
	Status         string `json:"status"`
	Reason         string `json:"reason"`
	Replied        bool   `json:"replied"`
}

func threadKey(i int) string { return fmt.Sprintf("T%d", i+1) }

// oneLine flattens a value that heads a thread entry (path, author) so it
// can't break the file's layout.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// writeThreads writes the open threads for the agent to read. Thread keys
// start at column 0; comment text is indented, so a comment can't pose as
// another thread. truncated notes that GitHub has more threads than these.
func writeThreads(path string, ts []github.ReviewThread, truncated bool) error {
	var b strings.Builder
	if truncated {
		b.WriteString("Note: this PR has more open threads than are listed here; only these could be fetched.\n\n")
	}
	if len(ts) == 0 {
		b.WriteString("No open review threads.\n")
	}
	for i, t := range ts {
		fmt.Fprintf(&b, "%s %s:%d", threadKey(i), oneLine(t.Path), t.Line)
		if t.Outdated {
			b.WriteString(" (outdated)")
		}
		b.WriteString("\n")
		for _, c := range t.Comments {
			fmt.Fprintf(&b, "  %s:\n", oneLine(c.Author))
			for _, l := range strings.Split(c.Body, "\n") {
				b.WriteString("    " + l + "\n")
			}
		}
		b.WriteString("\n")
	}
	return os.WriteFile(path, []byte(b.String()), 0o600)
}

// WriteThreads writes the threads file for a review run outside the engine
// (ghost review --dry-run), in the same form the engine's reviews use.
func WriteThreads(path string, ts []github.ReviewThread, truncated bool) error {
	return writeThreads(path, ts, truncated)
}

// rateThreads joins the agent's thread verdicts to the threads by key. A key
// that names no thread, or one rated twice, is an error. A thread the agent
// didn't rate fails closed: blocking and still there.
func rateThreads(ts []github.ReviewThread, got []agent.ThreadVerdict) ([]ThreadRating, error) {
	known := map[string]bool{}
	for i := range ts {
		known[threadKey(i)] = true
	}
	byKey := map[string]agent.ThreadVerdict{}
	for _, v := range got {
		if !known[v.Key] {
			return nil, fmt.Errorf("agent rated thread %q, which is not in the threads file", v.Key)
		}
		if _, dup := byKey[v.Key]; dup {
			return nil, fmt.Errorf("agent rated thread %q more than once", v.Key)
		}
		byKey[v.Key] = v
	}
	rs := make([]ThreadRating, 0, len(ts))
	for i, t := range ts {
		key := threadKey(i)
		r := ThreadRating{ID: t.ID, Key: key, Path: t.Path, Line: t.Line, FirstCommentID: t.FirstCommentID,
			Mine: len(t.Comments) > 0 && t.Comments[0].Mine}
		if v, ok := byKey[key]; ok {
			r.Severity, r.Status, r.Reason = v.Severity, v.Status, v.Reason
		} else {
			r.Severity, r.Status, r.Reason = "blocking", agent.StillThere, "not rated by the agent"
		}
		rs = append(rs, r)
	}
	return rs, nil
}

// Where names the thread's place: path:line, or the path alone for a
// file-level thread, which has no line.
func (t ThreadRating) Where() string {
	if t.Line == 0 {
		return t.Path
	}
	return fmt.Sprintf("%s:%d", t.Path, t.Line)
}

// enforceVerdict requests changes when a blocking thread is still there,
// whatever the agent said. The note explains the change; "" if unchanged.
func enforceVerdict(verdict string, rs []ThreadRating) (string, string) {
	if verdict == string(agent.RequestChanges) {
		return verdict, ""
	}
	var where []string
	for _, r := range rs {
		if r.Severity == "blocking" && r.Status == agent.StillThere {
			where = append(where, r.Where())
		}
	}
	switch len(where) {
	case 0:
		return verdict, ""
	case 1:
		return string(agent.RequestChanges), fmt.Sprintf("Changes requested because 1 open thread is still unresolved: %s.", where[0])
	}
	return string(agent.RequestChanges), fmt.Sprintf("Changes requested because %d open threads are still unresolved: %s.", len(where), strings.Join(where, ", "))
}

func replyMarker(id string) string { return "<!-- ghost-thread-reply:" + id + " -->" }

// replyText is the reply to post on t's thread, or "" when none is due:
// "still there" confirms someone else's thread (never the user's own), and
// "looks fixed" is allowed on any. not_an_issue never reaches GitHub.
func replyText(t ThreadRating, headSHA string) string {
	switch t.Status {
	case agent.StillThere:
		if t.Mine {
			return ""
		}
		return "I've also confirmed this issue.\n" + replyMarker(t.ID)
	case agent.LooksFixed:
		if len(headSHA) > 7 {
			headSHA = headSHA[:7]
		}
		return fmt.Sprintf("This looks fixed as of %s: %s\n%s", headSHA, t.Reason, replyMarker(t.ID))
	}
	return ""
}

// postReplies replies in the open threads the review confirmed or found
// fixed. It runs after the review is Posted and never fails it: problems go
// to the audit log. The threads are fetched again so it only replies where a
// thread is still open and doesn't already carry Ghost's reply marker; if
// that fetch fails it sends nothing.
func (e *Engine) postReplies(ctx context.Context, r *store.Review) {
	if e.d.GetThreads == nil || e.d.ReplyToThread == nil || r.Threads == "" {
		return
	}
	var rs []ThreadRating
	if err := json.Unmarshal([]byte(r.Threads), &rs); err != nil {
		return
	}
	due := false
	for _, t := range rs {
		if !t.Replied && t.FirstCommentID != 0 && replyText(t, r.HeadSHA) != "" {
			due = true
		}
	}
	if !due {
		return
	}
	live, _, err := e.d.GetThreads(ctx, r.Repo, r.Number)
	if err != nil {
		e.audit(r.PRID, r.ID, "reply failed", "could not re-fetch the threads, so no replies were sent: "+err.Error())
		return
	}
	open := map[string]github.ReviewThread{}
	for _, t := range live {
		open[t.ID] = t
	}
	changed := false
	for i, t := range rs {
		text := replyText(t, r.HeadSHA)
		lt, still := open[t.ID]
		if text == "" || t.Replied || t.FirstCommentID == 0 || !still {
			continue
		}
		marked := false
		for _, c := range lt.Comments {
			if strings.Contains(c.Body, replyMarker(t.ID)) {
				marked = true
			}
		}
		if marked {
			continue
		}
		where := t.Where()
		if lt.CommentsTruncated {
			// Ghost's earlier reply may be among the comments not fetched.
			e.audit(r.PRID, r.ID, "reply skipped", "thread on "+where+" has more comments than Ghost reads, so an earlier reply can't be ruled out")
			continue
		}
		if found := secrets.Scan(text); len(found) > 0 {
			e.audit(r.PRID, r.ID, "reply skipped", "possible secret in reply on "+where+": "+secrets.Kinds(found))
			continue
		}
		if err := e.d.ReplyToThread(ctx, r.Repo, r.Number, t.FirstCommentID, text); err != nil {
			e.audit(r.PRID, r.ID, "reply failed", "reply on "+where+": "+err.Error())
			continue
		}
		rs[i].Replied = true
		changed = true
		e.audit(r.PRID, r.ID, "replied", "replied on "+where)
	}
	if changed {
		if b, err := json.Marshal(rs); err == nil {
			r.Threads = string(b)
			e.save(r)
		}
	}
}
