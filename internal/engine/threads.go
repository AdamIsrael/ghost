package engine

import (
	"fmt"
	"os"
	"strings"

	"github.com/AdamIsrael/ghost/internal/agent"
	"github.com/AdamIsrael/ghost/internal/github"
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

// enforceVerdict requests changes when a blocking thread is still there,
// whatever the agent said. The note explains the change; "" if unchanged.
func enforceVerdict(verdict string, rs []ThreadRating) (string, string) {
	if verdict == string(agent.RequestChanges) {
		return verdict, ""
	}
	var where []string
	for _, r := range rs {
		if r.Severity == "blocking" && r.Status == agent.StillThere {
			where = append(where, fmt.Sprintf("%s:%d", r.Path, r.Line))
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
