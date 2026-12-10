package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/AdamIsrael/ghost/internal/agent"
	"github.com/AdamIsrael/ghost/internal/config"
	"github.com/AdamIsrael/ghost/internal/engine"
	"github.com/AdamIsrael/ghost/internal/github"
	"github.com/AdamIsrael/ghost/internal/prbody"
	"github.com/AdamIsrael/ghost/internal/preflight"
	"github.com/AdamIsrael/ghost/internal/store"
	"github.com/AdamIsrael/ghost/internal/textsafe"
)

// clean and cleanLine make untrusted GitHub text safe to draw.
var clean, cleanLine = textsafe.Clean, textsafe.Line

// fit truncates s with "…" and pads it to exactly w terminal cells.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = ansi.Truncate(s, w, "…")
	if pad := w - lipgloss.Width(s); pad > 0 {
		s += strings.Repeat(" ", pad)
	}
	return s
}

// block fits each line to width and clips or pads to exactly height lines.
func block(ls []string, width, height int) string {
	out := make([]string, height)
	for i := range out {
		line := ""
		if i < len(ls) {
			line = ls[i]
		}
		out[i] = fit(line, width)
	}
	return strings.Join(out, "\n")
}

// renderFilterBar draws the view tabs. more marks views whose query matched
// more PRs than the view fetched ("50+").
func (sty styles) renderFilterBar(views []config.View, active int, counts map[string]int, more map[string]bool, width int) string {
	labels := make([]string, len(views))
	widths := make([]int, len(views))
	for i, v := range views {
		count := "…"
		if n, ok := counts[v.Name]; ok {
			count = fmt.Sprint(n)
			if more[v.Name] {
				count += "+"
			}
		}
		label := fmt.Sprintf(" %s (%s) ", cleanLine(v.Name), count)
		widths[i] = lipgloss.Width(label)
		if i == active {
			label = sty.activeTab.Render(label)
		}
		labels[i] = label
	}
	// Show the widest run of tabs around the active one that fits, so the
	// active view is never scrolled off; ‹ › mark hidden tabs.
	lo, hi := 0, len(views)
	if total := sum(widths) + len(widths); total > width-len("Views: ") && len(views) > 0 {
		avail := width - len("Views: ") - 4
		lo, hi = active, active+1
		used := widths[active]
		for grew := true; grew; {
			grew = false
			if hi < len(views) && used+widths[hi]+1 <= avail {
				used += widths[hi] + 1
				hi++
				grew = true
			}
			if lo > 0 && used+widths[lo-1]+1 <= avail {
				lo--
				used += widths[lo] + 1
				grew = true
			}
		}
	}
	parts := []string{"Views:"}
	if lo > 0 {
		parts = append(parts, sty.muted.Render("‹"))
	}
	parts = append(parts, labels[lo:hi]...)
	if hi < len(views) {
		parts = append(parts, sty.muted.Render("›"))
	}
	return fit(strings.Join(parts, " ")+"  "+sty.muted.Render("tab view · ←/→ pane · n new · e edit · d delete · o open · r review · P post · a approve · p pause · R refresh · t theme · q quit"), width)
}

func sum(xs []int) int {
	t := 0
	for _, x := range xs {
		t += x
	}
	return t
}

// renderRow draws one PR in the list. sel marks the cursor's row; focused is
// false while the details pane has focus, which dims the selection to bold.
func (sty styles) renderRow(pr github.PR, width int, sel, focused bool) string {
	st := pr.Status()
	// A leading + (and bold status) marks new commits since your review.
	mark := " "
	headStyle, restStyle := sty.status(st), lipgloss.NewStyle()
	if pr.NewSinceMyReview() {
		mark, headStyle = "+", headStyle.Bold(true)
	}
	head := fmt.Sprintf("%s%s %-17s", mark, st.Icon(), st)
	if sel && !focused {
		headStyle, restStyle = lipgloss.NewStyle().Bold(true), restStyle.Bold(true)
	} else if sel {
		// Status colors aren't contrast-checked against the selection color,
		// so the selected row's status uses the foreground (bold) instead.
		headStyle, restStyle = sty.onSelection(lipgloss.NewStyle().Bold(true)), sty.onSelection(restStyle)
	}
	hw := lipgloss.Width(head)
	if width <= hw {
		return headStyle.Render(fit(head, width))
	}
	rest := fit(fmt.Sprintf(" %s#%d %s", cleanLine(pr.Repo), pr.Number, cleanLine(pr.Title)), width-hw)
	return headStyle.Render(head) + restStyle.Render(rest)
}

func (sty styles) ciStyled(state string) string {
	label := cleanLine(ciLabel(state))
	switch state {
	case "SUCCESS":
		return sty.success.Render(label)
	case "PENDING", "EXPECTED":
		return sty.warning.Render(label)
	case "FAILURE", "ERROR":
		return sty.err.Render(label)
	}
	return label
}

func (sty styles) renderList(prs []github.PR, cursor, width, height int, empty string, focused bool) string {
	if len(prs) == 0 {
		// Wrap: an explanation (e.g. why GitHub returned nothing) can be
		// longer than the pane is wide.
		var ls []string
		for _, line := range strings.Split(ansi.Wordwrap(empty, max(width-1, 10), " "), "\n") {
			ls = append(ls, sty.muted.Render(line))
		}
		return block(ls, width, height)
	}
	start := 0
	if cursor >= height {
		start = cursor - height + 1
	}
	var ls []string
	for i := start; i < len(prs) && i < start+height; i++ {
		ls = append(ls, sty.renderRow(prs[i], width, i == cursor, focused))
	}
	return block(ls, width, height)
}

func ciLabel(state string) string {
	switch state {
	case "":
		return "none"
	case "SUCCESS":
		return "✓ passing"
	case "PENDING", "EXPECTED":
		return "◐ pending"
	case "FAILURE", "ERROR":
		return "✗ failing"
	}
	return strings.ToLower(state)
}

func reviewLabel(decision string) string {
	if decision == "" {
		return "none"
	}
	return strings.ToLower(strings.ReplaceAll(decision, "_", " "))
}

// renderDetail draws the selected PR's detail lines (see detailLines) from
// line scroll on, clamped so the pane never scrolls past its content. When
// lines remain below, the last row says how many.
func (sty styles) renderDetail(pr *github.PR, rs engine.PRState, desc []prbody.Line, ready bool, logPath string, now time.Time, scroll, width, height int) string {
	ls := sty.detailLines(pr, rs, desc, ready, logPath, now, width)
	scroll = min(max(scroll, 0), maxDetailScroll(len(ls), height))
	ls = ls[scroll:]
	if len(ls) > height {
		hidden := len(ls) - (height - 1)
		ls = append(ls[:height-1:height-1], sty.muted.Render(fmt.Sprintf("↓ %d more", hidden)))
	}
	return block(ls, width, height)
}

// maxDetailScroll is the furthest a pane of height rows showing total lines
// can scroll: 0 when everything fits.
func maxDetailScroll(total, height int) int { return max(total-height, 0) }

// detailLines builds every line of the selected PR's detail pane. desc is its
// rendered description; ready is false while it's still being rendered.
// logPath is where the full audit messages are logged ("" = nowhere). now is
// the clock the PR's opened/updated times are shown against.
func (sty styles) detailLines(pr *github.PR, rs engine.PRState, desc []prbody.Line, ready bool, logPath string, now time.Time, width int) []string {
	if pr == nil {
		return []string{sty.muted.Render("No pull request selected")}
	}
	st := pr.Status()
	sha := cleanLine(pr.HeadSHA)
	if len(sha) > 7 {
		sha = sha[:7]
	}
	ls := []string{
		sty.heading.Render(fmt.Sprintf("%s#%d  %s", cleanLine(pr.Repo), pr.Number, cleanLine(pr.Title))),
		fmt.Sprintf("by %s  %s %s  %d files", sty.info.Render("@"+cleanLine(pr.Author)),
			sty.success.Render(fmt.Sprintf("+%d", pr.Additions)), sty.err.Render(fmt.Sprintf("−%d", pr.Deletions)), pr.ChangedFiles),
	}
	if line := prDates(*pr, now); line != "" {
		ls = append(ls, sty.muted.Render(line))
	}
	ls = append(ls,
		fmt.Sprintf("Status: %s   CI: %s   Review: %s", sty.status(st).Render(fmt.Sprintf("%s %s", st.Icon(), st)),
			sty.ciStyled(pr.CIState), cleanLine(reviewLabel(pr.ReviewDecision))),
		fmt.Sprintf("%s → %s  (%s)", cleanLine(pr.HeadRef), cleanLine(pr.BaseRef), sha),
		sty.muted.Render(cleanLine(pr.URL)),
	)
	if line := sinceMyReview(*pr); line != "" {
		ls = append(ls, sty.warning.Bold(true).Render(line))
	}
	ls = append(ls, "")
	ls = append(ls, sty.reviewLines(rs, pr.HeadSHA, logPath, width)...)
	if tl := sty.threadLines(rs.Threads, pr.OpenThreads, rs.ThreadsHold); tl != nil {
		ls = append(ls, "")
		ls = append(ls, tl...)
	}
	ls = append(ls, "", sty.heading.Render("── Description ──"))
	if !ready {
		ls = append(ls, sty.muted.Render("…"))
	} else if len(desc) == 0 {
		ls = append(ls, sty.muted.Render("(no description)"))
	} else {
		for _, l := range desc {
			ls = append(ls, sty.descLine(l))
		}
	}
	return ls
}

type statusInfo struct {
	SpendUSD     float64
	MaxDailyUSD  float64
	LastPoll     time.Time
	Err          string
	Checks       []preflight.Result
	Running      int
	Queued       int
	Paused       bool
	BudgetPaused bool
}

func (sty styles) renderStatusBar(si statusInfo, width int) string {
	last := "—"
	if !si.LastPoll.IsZero() {
		last = si.LastPoll.Format("15:04")
	}
	parts := []string{
		fmt.Sprintf("Spend today %s / $%.2f", sty.warning.Render(fmt.Sprintf("$%.2f", si.SpendUSD)), si.MaxDailyUSD),
		fmt.Sprintf("Reviews %d running · %d queued", si.Running, si.Queued),
		"Last poll " + last,
	}
	if si.Paused {
		parts = append(parts, sty.warning.Render("⏸ paused"))
	}
	if si.BudgetPaused {
		parts = append(parts, sty.warning.Render("budget reached"))
	}
	var checks []string
	for _, c := range si.Checks {
		mark := "✓"
		if !c.OK {
			mark = "✗"
		}
		checks = append(checks, c.Name+" "+mark)
	}
	if len(checks) > 0 {
		parts = append(parts, strings.Join(checks, " "))
	}
	line := strings.Join(parts, " · ")
	if si.Err != "" {
		line += "  " + sty.err.Render("⚠ "+cleanLine(si.Err))
	}
	for _, c := range si.Checks {
		if !c.OK && c.Fix != "" {
			line += "  " + sty.err.Render(fmt.Sprintf("⚠ %s: %s — %s", c.Name, cleanLine(c.Detail), cleanLine(c.Fix)))
			break
		}
	}
	return fit(line, width)
}

// maxEventLines caps how many lines one audit event takes once wrapped, so
// a long error (e.g. an agent's stderr) can't push the rest off the pane;
// the log has it in full.
const maxEventLines = 6

// threadLines lists the review's ratings of threads still open on GitHub;
// threads resolved since are left out. When holds is set (auto-approve with
// no_blocking_comments), a blocking thread is marked as holding auto-approve.
// Path and reason are untrusted.
func (sty styles) threadLines(ts []engine.ThreadRating, open []github.OpenThread, holds bool) []string {
	isOpen := make(map[string]bool, len(open))
	for _, o := range open {
		isOpen[o.ID] = true
	}
	var shown []engine.ThreadRating
	for _, t := range ts {
		if isOpen[t.ID] {
			shown = append(shown, t)
		}
	}
	if len(shown) == 0 {
		return nil
	}
	locs := make([]string, len(shown))
	w := 0
	for i, t := range shown {
		locs[i] = cleanLine(t.Where())
		w = max(w, lipgloss.Width(locs[i]))
	}
	ls := []string{sty.heading.Render(fmt.Sprintf("Open threads (%d)", len(shown)))}
	for i, t := range shown {
		mark, label := sty.success.Render("✓"), ""
		switch t.Status {
		case agent.StillThere:
			label = "still there"
		case agent.LooksFixed:
			label = "looks fixed"
		case agent.NotAnIssue:
			mark, label = sty.err.Render("✗"), "disagree: "+cleanLine(t.Reason)
		default:
			label = cleanLine(t.Status)
		}
		// Pad by display cells, not bytes or runes, so wide paths line up.
		loc := locs[i] + strings.Repeat(" ", w-lipgloss.Width(locs[i]))
		line := fmt.Sprintf("  %s %s  %-8s  %s", mark, loc, cleanLine(t.Severity), label)
		if t.Replied {
			line += "  (replied)"
		}
		if holds && t.Severity == "blocking" {
			line += sty.warning.Render(" ← holds auto-approve")
		}
		ls = append(ls, line)
	}
	return ls
}

func (sty styles) reviewLines(st engine.PRState, prHead, logPath string, width int) []string {
	head := sty.heading.Render("── Audit trail ──")
	if logPath != "" {
		head += sty.muted.Render("  full text in " + cleanLine(homeRel(logPath)))
	}
	ls := []string{head}
	if len(st.Audit) == 0 {
		ls = append(ls, sty.muted.Render("No activity yet."))
	}
	for _, ev := range st.Audit {
		ev := wrapIndented(fmt.Sprintf("%s %s — %s", sty.muted.Render(ev.At.Local().Format("15:04")), cleanLine(ev.Kind), strings.TrimSpace(clean(ev.Message))), width)
		if len(ev) > maxEventLines {
			ev = append(ev[:maxEventLines-1], sty.muted.Render("  … (cut)"))
		}
		ls = append(ls, ev...)
	}
	r := st.Latest
	if r == nil {
		return ls
	}
	waiting := r.State == store.Ready || r.State == store.PostUnknown || r.Approval == store.ApprovalPending
	if waiting && prHead != "" && r.HeadSHA != prHead {
		ls = append(ls, "", sty.warning.Render(fmt.Sprintf("⚠ PR has new commits since this review (reviewed %.7s, now %.7s)",
			cleanLine(r.HeadSHA), cleanLine(prHead))))
	}
	switch r.State {
	case store.Queued:
		if st.Waiting != "" {
			ls = append(ls, "", sty.warning.Render("── Queued, waiting: "+cleanLine(st.Waiting)+" ──"))
		} else {
			ls = append(ls, "", sty.heading.Render("── Queued; starting… ──"))
		}
	case store.Running:
		ls = append(ls, "", sty.heading.Render("── Reviewing… ──"))
	case store.Ready:
		ls = append(ls, "", sty.special.Bold(true).Render(fmt.Sprintf("── Pending review: %s, $%.2f (press P to post) ──", cleanLine(r.Verdict), r.CostUSD)))
		ls = append(ls, strings.Split(ansi.Wrap(clean(r.Summary), max(width, 1), " "), "\n")...)
		if r.VerdictNote != "" {
			// Posted only when the review goes up as a request for changes.
			ls = append(ls, sty.warning.Render(ansi.Wrap(cleanLine(r.VerdictNote), max(width, 1), " ")))
		}
		for _, c := range st.Comments {
			ls = append(ls, wrapIndented(fmt.Sprintf("%s:%d [%s] %s", cleanLine(c.Path), c.Line, cleanLine(c.Severity), strings.TrimSpace(clean(c.Body))), width)...)
		}
	case store.Posting:
		ls = append(ls, "", sty.heading.Render("── Posting… ──"))
	case store.PostUnknown:
		ls = append(ls, "", sty.err.Render("── Post result unknown; press P to check GitHub and retry ──"))
		ls = append(ls, strings.Split(ansi.Wrap(clean(r.Summary), max(width, 1), " "), "\n")...)
	case store.Blocked:
		ls = append(ls, "", sty.err.Render("── Review blocked; it will not be posted ──"), cleanLine(r.Error))
	}
	if line := sty.approvalLine(r); line != "" {
		ls = append(ls, "", line)
	}
	return ls
}

// sinceMyReview describes new commits since your latest review, or "".
func sinceMyReview(pr github.PR) string {
	if !pr.NewSinceMyReview() {
		return ""
	}
	what, did := "review", "reviewed"
	if pr.MyReviewState == "APPROVED" {
		what, did = "approval", "approved"
	}
	was := "an earlier commit"
	if pr.MyReviewSHA != "" {
		was = fmt.Sprintf("%.7s", cleanLine(pr.MyReviewSHA))
	}
	change := "New commits"
	if pr.ForcePushedSinceMyReview() {
		change = "Force-pushed"
	}
	return fmt.Sprintf("+ %s since your %s (%s %s, now at %.7s)", change, what, did, was, cleanLine(pr.HeadSHA))
}

// prDates says when the PR was opened and last updated, relative to now
// ("Opened 12d ago (Nov 23)   Updated 3h ago"), or "" if neither is known.
func prDates(pr github.PR, now time.Time) string {
	var parts []string
	if c := pr.CreatedAt; !c.IsZero() {
		c = c.In(now.Location())
		layout := "Jan 2"
		if c.Year() != now.Year() {
			layout = "Jan 2, 2006"
		}
		parts = append(parts, fmt.Sprintf("Opened %s (%s)", ago(c, now), c.Format(layout)))
	}
	if u := pr.UpdatedAt; !u.IsZero() {
		parts = append(parts, "Updated "+ago(u, now))
	}
	return strings.Join(parts, "   ")
}

// ago is how long before now t was, in its largest whole unit ("3h ago").
// A t after now (clock skew) is "just now".
func ago(t, now time.Time) string {
	d := now.Sub(t)
	days := int(d.Hours() / 24)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case days < 30:
		return fmt.Sprintf("%dd ago", days)
	case days < 365:
		return fmt.Sprintf("%dmo ago", days/30)
	default:
		return fmt.Sprintf("%dy ago", days/365)
	}
}

// homeRel shows a path under the home directory as ~/….
func homeRel(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if rel, ok := strings.CutPrefix(p, home+string(filepath.Separator)); ok {
			return "~/" + rel
		}
	}
	return p
}

// wrapIndented wraps s, which may hold newlines, to width and indents every
// line after the first, so a long item reads as one block.
func wrapIndented(s string, width int) []string {
	const indent = "  "
	room := max(width-len(indent), 10)
	var out []string
	for _, para := range strings.Split(s, "\n") {
		for _, l := range strings.Split(ansi.Wrap(para, room, " "), "\n") {
			if len(out) > 0 {
				l = strings.TrimRight(indent+l, " ")
			}
			out = append(out, l)
		}
	}
	return out
}

func (sty styles) approvalLine(r *store.Review) string {
	note := cleanLine(r.ApprovalNote)
	switch r.Approval {
	case store.ApprovalPending:
		return sty.special.Bold(true).Render("── Approval pending: meets the auto-approve rules (press a to approve) ──")
	case store.ApprovalWaiting:
		return sty.warning.Render("Approval waiting: " + note)
	case store.ApprovalApproving:
		return "Approving…"
	case store.ApprovalApproved:
		return sty.success.Bold(true).Render("✓ Approved")
	case store.ApprovalNo:
		return sty.muted.Render("Not approved: " + note)
	case store.ApprovalFailed:
		return sty.err.Render("Approval failed: " + note)
	case store.ApprovalUnknown:
		return sty.err.Render("Approval result unknown; press a to check GitHub and retry")
	}
	return ""
}

func (sty styles) descLine(l prbody.Line) string {
	t := cleanLine(l.Text) // the body is untrusted; entities can decode to controls
	switch l.Kind {
	case prbody.Heading:
		return sty.heading.Render(t)
	case prbody.Muted:
		return sty.muted.Render(t)
	case prbody.Summary:
		return sty.info.Render(t)
	}
	return t
}
