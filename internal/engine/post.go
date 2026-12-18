package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AdamIsrael/ghost/internal/agent"
	"github.com/AdamIsrael/ghost/internal/config"
	"github.com/AdamIsrael/ghost/internal/github"
	"github.com/AdamIsrael/ghost/internal/secrets"
	"github.com/AdamIsrael/ghost/internal/store"
)

// PostPending posts a PR's finished review (state ready), or retries one
// whose earlier post may not have reached GitHub (state post-unknown). event
// is the review type the user picked (a github.Event* constant), or "" for
// the one the agent's verdict gives. A retry always uses the type of the
// first attempt, which may already be on GitHub. reviewID, when not 0, is
// the review the user read: a newer one is refused rather than posted in
// its place. It returns the outcome line it audited.
func (e *Engine) PostPending(ctx context.Context, repo string, number int, reviewID int64, event string) (string, error) {
	switch event {
	case "", github.EventComment, github.EventRequestChanges, github.EventApprove:
	default:
		return "", fmt.Errorf("unknown review type %q", event)
	}
	if why := e.DisabledAction(repo, event); why != "" {
		return "", errors.New(why)
	}
	ctx, done, err := e.op(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	r, err := e.d.Store.LatestReview(repo, number)
	if err != nil {
		return "", err
	}
	if r == nil || (r.State != store.Ready && r.State != store.PostUnknown) {
		return "", errors.New("no review is waiting to be posted")
	}
	if reviewID != 0 && r.ID != reviewID {
		return "", errNewerReview
	}
	return e.post(ctx, r, event)
}

// eventFor is the review type an agent's verdict posts as when the user
// doesn't pick one: an approval is never sent this way, only as a comment.
func eventFor(verdict string) string {
	if verdict == string(agent.RequestChanges) {
		return github.EventRequestChanges
	}
	return github.EventComment
}

// errNewerReview: the review the user chose for isn't the latest any more.
var errNewerReview = errors.New("a newer review is ready; press P again")

func marker(id int64) string { return fmt.Sprintf("<!-- ghost-review-id:%d -->", id) }

const (
	approvedWhenPosting      = "approved by you when posting"
	approvedWhenPostingFound = "approved by you when posting (found on GitHub from the earlier attempt)"
	ownPRApproveRefused      = "posted as a comment: GitHub refused the approval (it doesn't allow approving your own pull request)"
)

// afterPosted runs once r is on GitHub: thread replies, then the approval.
// A review posted as an approval is the user's approval, so auto-approve's
// rules don't run for it; any other review goes to them as before.
func (e *Engine) afterPosted(ctx context.Context, r *store.Review, approved bool, note string) {
	e.postReplies(ctx, r)
	if approved {
		e.setApproval(r, r.Approval, store.ApprovalApproved, note)
		return
	}
	e.evaluateApproval(ctx, r, nil)
}

// post publishes r as event ("" = from the verdict). It first claims the
// review (ready/post-unknown → posting) so concurrent callers can't post it
// twice. A definite 4xx rejection returns it to ready; any other failure
// leaves it post-unknown, and the next attempt checks GitHub for its marker
// before posting again, with the type the first attempt used.
func (e *Engine) post(ctx context.Context, r *store.Review, event string) (string, error) {
	from := r.State
	ok, err := e.d.Store.TransitionState(r.ID, from, store.Posting)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errors.New("this review is already being posted")
	}
	r.State = store.Posting
	switch {
	case from == store.PostUnknown && r.PostEvent != "":
		event = r.PostEvent // the first attempt may be on GitHub already
	case event == "":
		event = eventFor(r.Verdict)
		if e.DisabledAction(r.Repo, event) != "" {
			event = github.EventComment
		}
	}
	// downgraded says why a request-changes verdict posts as a comment: the
	// repo disables requesting changes. It holds however the comment was
	// chosen (the verdict, the P prompt, or a retry of either), so Ghost's
	// reason for requesting changes is never dropped.
	downgraded := ""
	if event == github.EventComment && eventFor(r.Verdict) == github.EventRequestChanges {
		downgraded = e.DisabledAction(r.Repo, github.EventRequestChanges)
	}
	r.PostEvent = event
	e.save(r)
	e.notify()
	approve := event == github.EventApprove

	if from == store.PostUnknown && e.d.HasReview != nil {
		found, err := e.d.HasReview(ctx, r.Repo, r.Number, marker(r.ID))
		if err != nil {
			r.State = store.PostUnknown
			e.save(r)
			return "", err
		}
		if found {
			r.State = store.Posted
			e.save(r)
			msg := "found on GitHub from the earlier attempt; not posted again"
			e.audit(r.PRID, r.ID, "posted", msg)
			e.afterPosted(ctx, r, approve, approvedWhenPostingFound)
			return msg, nil
		}
	}

	var comments []agent.InlineComment
	if err := json.Unmarshal([]byte(r.Comments), &comments); err != nil {
		r.State = from
		e.save(r)
		return "", err
	}
	// Re-check: the stored text is what gets posted.
	if found := secrets.Scan(reviewText(r.Summary+"\n"+r.VerdictNote, comments)); len(found) > 0 {
		r.State, r.Error = store.Blocked, "possible secret in review: "+secrets.Kinds(found)
		e.save(r)
		e.audit(r.PRID, r.ID, "blocked", r.Error+"; it will not be posted")
		return "", errors.New(r.Error)
	}
	footer, err := e.message(e.cfg.ReviewFooter, r)
	if err != nil {
		r.State = from
		e.save(r)
		return "", fmt.Errorf("review_footer: %w", err)
	}
	body := r.Summary
	// Ghost's reason for requesting changes stays with the verdict, even
	// when it posts as a comment because requesting changes is disabled.
	if (event == github.EventRequestChanges || downgraded != "") && r.VerdictNote != "" {
		body = strings.TrimRight(body, "\n") + "\n\n" + r.VerdictNote
	}
	if footer != "" {
		body += "\n\n" + footer
	}
	p := github.ReviewPost{CommitID: r.HeadSHA, Event: event, Body: body + "\n" + marker(r.ID)}
	for _, c := range comments {
		label := github.NitPrefix
		if c.Severity == "blocking" {
			label = "**Blocking:** "
		}
		rc := github.ReviewComment{Path: c.Path, Line: c.Line, Body: label + c.Body}
		if c.OutsideDiff {
			p.Unattached = append(p.Unattached, rc)
		} else {
			p.Comments = append(p.Comments, rc)
		}
	}
	res, found, err := e.postWithRetry(ctx, r, p)
	if err != nil {
		if github.IsClientError(err) {
			r.State = store.Ready
			e.save(r)
			e.audit(r.PRID, r.ID, "post failed", err.Error())
		} else {
			r.State = store.PostUnknown
			e.save(r)
			e.audit(r.PRID, r.ID, "post failed", err.Error()+"; it may have reached GitHub, so P checks before posting again")
		}
		return "", err
	}
	r.State = store.Posted
	e.save(r)
	if found {
		msg := "found on GitHub after a failed response; not posted again"
		e.audit(r.PRID, r.ID, "posted", msg)
		e.afterPosted(ctx, r, approve, approvedWhenPostingFound)
		return msg, nil
	}
	msg := fmt.Sprintf("%s with %d inline comments", p.Event, len(p.Comments))
	if n := len(p.Unattached); n > 0 {
		msg += fmt.Sprintf("; %d outside the diff listed in the body", n)
	}
	if res.Folded {
		msg += "; inline comments folded into the body"
		if res.FoldReason != "" {
			msg += " (GitHub: " + res.FoldReason + ")"
		} else {
			msg += " (GitHub rejected their positions)"
		}
	}
	if downgraded != "" {
		msg += "; posted as a comment: " + downgraded
	}
	if res.Downgraded {
		if approve {
			msg += "; " + ownPRApproveRefused
		} else {
			msg += "; posted as a comment (GitHub rejected the review event)"
		}
	}
	e.audit(r.PRID, r.ID, "posted", msg)
	e.afterPosted(ctx, r, approve && !res.Downgraded, approvedWhenPosting)
	return msg, nil
}

// Rereview queues a fresh review of pr's head, using the PR's last agent (or
// the default), unless one is already queued or running.
func (e *Engine) Rereview(pr github.PR) error {
	latest, err := e.d.Store.LatestReview(pr.Repo, pr.Number)
	if err != nil {
		return err
	}
	agentName := e.cfg.DefaultAgent
	if latest != nil {
		if _, ok := e.cfg.Agents[latest.Agent]; ok {
			agentName = latest.Agent
		}
	}
	return e.reviewNow(pr, agentName, "re-review requested")
}

// ReviewNow queues a review of pr right away with agentName ("" = the
// default agent), as `ghost review <pr>` does: it runs even if this commit
// was reviewed before, because someone asked for it.
func (e *Engine) ReviewNow(pr github.PR, agentName string) error {
	if agentName == "" {
		agentName = e.cfg.DefaultAgent
	}
	if _, ok := e.cfg.Agents[agentName]; !ok {
		return fmt.Errorf("unknown agent %q", agentName)
	}
	return e.reviewNow(pr, agentName, "review requested")
}

func (e *Engine) reviewNow(pr github.PR, agentName, why string) error {
	e.rereviewMu.Lock()
	defer e.rereviewMu.Unlock()
	latest, err := e.d.Store.LatestReview(pr.Repo, pr.Number)
	if err != nil {
		return err
	}
	if latest != nil && (latest.State == store.Queued || latest.State == store.Running) {
		return errors.New("a review of this PR is already queued or running")
	}
	prID, err := e.d.Store.UpsertPR(pr)
	if err != nil {
		return err
	}
	if !e.enqueueAudited(prID, pr.HeadSHA, agentName, true,
		fmt.Sprintf("%s, agent %s, commit %.7s", why, agentName, pr.HeadSHA)) {
		return errors.New("could not queue the review")
	}
	e.poke()
	return nil
}

// message renders an operator message template (review_footer or
// approval_message) for r. An empty template renders as "".
func (e *Engine) message(text string, r *store.Review) (string, error) {
	return config.RenderMessage(text, config.MessageData{
		Agent: r.Agent, Model: e.cfg.Agents[r.Agent].Model,
		Repo: r.Repo, Number: r.Number, HeadSHA: fmt.Sprintf("%.7s", r.HeadSHA),
	})
}

// postWithRetry posts p, retrying transient failures (GitHub 5xx, network)
// after each of e.postRetryDelays. Before each retry it checks GitHub for the
// review's marker: a failed response may hide a review GitHub did create, in
// which case found is true and nothing is posted again.
func (e *Engine) postWithRetry(ctx context.Context, r *store.Review, p github.ReviewPost) (res github.PostResult, found bool, err error) {
	res, err = e.d.PostReview(ctx, r.Repo, r.Number, p)
	for _, d := range e.postRetryDelays {
		if err == nil || !github.Transient(err) || e.d.HasReview == nil {
			return res, false, err
		}
		select {
		case <-ctx.Done():
			return res, false, err
		case <-time.After(d):
		}
		ok, herr := e.d.HasReview(ctx, r.Repo, r.Number, marker(r.ID))
		if herr != nil {
			return res, false, err // can't tell; leave it post-unknown
		}
		if ok {
			return github.PostResult{}, true, nil
		}
		res, err = e.d.PostReview(ctx, r.Repo, r.Number, p)
	}
	return res, false, err
}
