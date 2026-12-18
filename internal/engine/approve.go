package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/AdamIsrael/ghost/internal/agent"
	"github.com/AdamIsrael/ghost/internal/config"
	"github.com/AdamIsrael/ghost/internal/github"
	"github.com/AdamIsrael/ghost/internal/policy"
	"github.com/AdamIsrael/ghost/internal/poller"
	"github.com/AdamIsrael/ghost/internal/store"
)

func approvalMarker(id int64) string { return fmt.Sprintf("<!-- ghost-approval-id:%d -->", id) }

func (e *Engine) decide(r *store.Review, pr github.PR) policy.Decision {
	return e.decideWith(e.cfg.AutoApprove, r, pr)
}

// decideWith applies rules (normally the configured [auto_approve]) to r.
func (e *Engine) decideWith(rules config.AutoApprove, r *store.Review, pr github.PR) policy.Decision {
	var comments []agent.InlineComment
	if err := json.Unmarshal([]byte(r.Comments), &comments); err != nil {
		// Fail closed: unreadable comments could hide blocking ones.
		return policy.Decision{Reasons: []string{"review comments are unreadable"}}
	}
	var threads []ThreadRating
	if err := json.Unmarshal([]byte(r.Threads), &threads); err != nil {
		// Fail closed: unreadable ratings could hide blocking threads.
		return policy.Decision{Reasons: []string{"review thread ratings are unreadable"}}
	}
	ratings := make(map[string]string, len(threads))
	for _, t := range threads {
		ratings[t.ID] = t.Severity
	}
	return policy.Evaluate(rules, policy.Input{PR: pr, Verdict: r.Verdict, Comments: comments, Ratings: ratings})
}

// blockedForApproval returns why r may not lead to an approval regardless of
// the rules: a newer review of the PR exists, or Ghost already approved (or
// may have approved) this commit through another review.
func (e *Engine) blockedForApproval(r *store.Review) string {
	if why := e.DisabledAction(r.Repo, github.EventApprove); why != "" {
		return why
	}
	if latest, err := e.d.Store.LatestReview(r.Repo, r.Number); err != nil || latest == nil || latest.ID != r.ID {
		if latest != nil {
			return fmt.Sprintf("superseded by review #%d", latest.ID)
		}
		return "could not confirm this is the latest review"
	}
	if done, err := e.d.Store.HeadApproved(r.PRID, r.HeadSHA, r.ID); err != nil || done {
		return "Ghost already approved this commit"
	}
	return ""
}

// ApprovalBlockers lists why auto-approve wouldn't approve the PR's waiting
// review now, using the same checks it does (whether or not auto-approve is
// on): nil when nothing would hold it. It changes nothing. The user may
// still approve over these when posting. reviewID, when not 0, is the review
// the user read; a newer one is refused.
func (e *Engine) ApprovalBlockers(ctx context.Context, repo string, number int, reviewID int64) ([]string, error) {
	r, err := e.d.Store.LatestReview(repo, number)
	if err != nil {
		return nil, err
	}
	if r == nil || (r.State != store.Ready && r.State != store.PostUnknown) {
		return nil, errors.New("no review is waiting to be posted")
	}
	if reviewID != 0 && r.ID != reviewID {
		return nil, errNewerReview
	}
	d, err := e.d.GetPR(ctx, repo, number)
	if err != nil {
		return nil, err
	}
	var why []string
	if d.PR.HeadSHA != r.HeadSHA {
		why = append(why, fmt.Sprintf("superseded: PR head moved to %.7s", d.PR.HeadSHA))
	}
	if b := e.blockedForApproval(r); b != "" {
		why = append(why, b)
	}
	// The rules as if auto-approve were on: "disabled" says nothing about
	// this PR, and the user is approving by hand.
	rules := e.cfg.AutoApprove
	rules.Enabled = true
	if dec := e.decideWith(rules, r, d.PR); !dec.Eligible {
		why = append(why, dec.Reasons...)
	}
	return why, nil
}

// evaluateApproval sets a posted review's approval state from the rules. pr
// is the PR's latest known state; nil fetches it.
func (e *Engine) evaluateApproval(ctx context.Context, r *store.Review, pr *github.PR) {
	if !e.cfg.AutoApprove.Enabled || r.State != store.Posted {
		return
	}
	if pr == nil {
		d, err := e.d.GetPR(ctx, r.Repo, r.Number)
		if err != nil {
			e.setApproval(r, r.Approval, store.ApprovalWaiting, "could not read the PR's status: "+err.Error())
			return
		}
		pr = &d.PR
	}
	if pr.HeadSHA != r.HeadSHA {
		e.setApproval(r, r.Approval, store.ApprovalNo, fmt.Sprintf("superseded: PR head moved to %.7s", pr.HeadSHA))
		return
	}
	if why := e.blockedForApproval(r); why != "" {
		e.setApproval(r, r.Approval, store.ApprovalNo, why)
		return
	}
	dec := e.decide(r, *pr)
	switch {
	case dec.Waiting:
		e.setApproval(r, r.Approval, store.ApprovalWaiting, dec.Summary())
	case !dec.Eligible:
		e.setApproval(r, r.Approval, store.ApprovalNo, dec.Summary())
	case e.cfg.AutoApprove.RequireConfirm:
		e.setApproval(r, r.Approval, store.ApprovalPending, "meets the auto-approve rules; press a to approve")
	default:
		if e.setApproval(r, r.Approval, store.ApprovalPending, "meets the auto-approve rules") {
			_ = e.approve(ctx, r) // outcome is audited
		}
	}
}

// setApproval moves r's approval from `from` to state, but only if the
// database still holds `from`: a writer holding a stale review can't
// overwrite a newer decision (e.g. a supersede). It writes only the approval
// columns, and audits only real changes from what r held before.
func (e *Engine) setApproval(r *store.Review, from, state, note string) bool {
	ok, err := e.d.Store.UpdateApproval(r.ID, from, state, note)
	if err != nil || !ok {
		return false
	}
	changed := r.Approval != state || r.ApprovalNote != note
	r.Approval, r.ApprovalNote = state, note
	if state == store.ApprovalUnknown {
		e.mu.Lock()
		e.unknownAt[r.ID] = e.d.Now()
		e.mu.Unlock()
	}
	if !changed {
		return true
	}
	kind := map[string]string{
		store.ApprovalWaiting: "approval waiting", store.ApprovalPending: "approval pending",
		store.ApprovalNo: "not approved", store.ApprovalApproved: "approved",
		store.ApprovalFailed: "approval failed", store.ApprovalUnknown: "approval failed",
	}[state]
	if kind != "" {
		e.audit(r.PRID, r.ID, kind, note)
	}
	return true
}

// recheckApprovals re-evaluates waiting approvals for the PRs in a poll
// result. In auto mode it also retries approvals whose result is unknown
// (approve checks GitHub for the earlier one first).
func (e *Engine) recheckApprovals(ctx context.Context, res poller.Result) {
	if !e.cfg.AutoApprove.Enabled || res.PRs == nil {
		return
	}
	states := []string{store.ApprovalWaiting}
	if !e.cfg.AutoApprove.RequireConfirm {
		states = append(states, store.ApprovalUnknown)
	}
	rs, err := e.d.Store.ApprovalsFor(res.PRs, states...)
	if err != nil {
		return
	}
	for i := range rs {
		r := &rs[i]
		if r.Approval == store.ApprovalUnknown {
			// Give an in-flight approval time to appear on GitHub before
			// checking for it; otherwise a retry could approve twice.
			e.mu.Lock()
			at, seen := e.unknownAt[r.ID]
			e.mu.Unlock()
			if seen && e.d.Now().Sub(at) < e.cfg.PollInterval.Duration {
				continue
			}
			_ = e.approve(ctx, r)
			continue
		}
		for _, pr := range res.PRs {
			if pr.Repo == r.Repo && pr.Number == r.Number {
				if len(pr.OpenThreads) > 0 && !pr.ThreadAuthorsKnown {
					// The poll can't tell Ghost's own nit threads apart;
					// read the PR, which can.
					e.evaluateApproval(ctx, r, nil)
					continue
				}
				pr := pr
				e.evaluateApproval(ctx, r, &pr)
			}
		}
	}
}

// Approve approves a PR whose review is pending approval, or retries one
// whose earlier approval may not have reached GitHub.
func (e *Engine) Approve(ctx context.Context, repo string, number int) error {
	ctx, done, err := e.op(ctx)
	if err != nil {
		return err
	}
	defer done()
	r, err := e.d.Store.LatestReview(repo, number)
	if err != nil {
		return err
	}
	if r == nil || (r.Approval != store.ApprovalPending && r.Approval != store.ApprovalUnknown) {
		return errors.New("nothing is waiting for approval")
	}
	return e.approve(ctx, r)
}

// approve claims the review's approval (pending/unknown → approving), checks
// the rules against the PR as it is now, and posts the approval.
func (e *Engine) approve(ctx context.Context, r *store.Review) error {
	if why := e.blockedForApproval(r); why != "" {
		e.setApproval(r, r.Approval, store.ApprovalNo, why)
		return errors.New(why)
	}
	from := r.Approval
	ok, err := e.d.Store.TransitionApproval(r.ID, from, store.ApprovalApproving)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("this PR is already being approved")
	}
	// r keeps its pre-claim state in memory so setApproval audits only real
	// changes; the database holds "approving" until the outcome is saved.
	e.notify()
	marker := approvalMarker(r.ID)

	if from == store.ApprovalUnknown && e.d.HasReview == nil {
		e.d.Store.UpdateApproval(r.ID, store.ApprovalApproving, from, r.ApprovalNote) // release the claim
		return errors.New("cannot check GitHub for the earlier approval, so it is not retried")
	}
	if from == store.ApprovalUnknown {
		found, err := e.d.HasReview(ctx, r.Repo, r.Number, marker)
		if err != nil {
			e.setApproval(r, store.ApprovalApproving, store.ApprovalUnknown, "could not check GitHub: "+err.Error())
			return err
		}
		if found {
			e.setApproval(r, store.ApprovalApproving, store.ApprovalApproved, "found on GitHub from the earlier attempt; not approved again")
			return nil
		}
	}

	d, err := e.d.GetPR(ctx, r.Repo, r.Number)
	if err != nil {
		// Nothing was sent. In auto mode fall back to waiting so the next
		// poll tries again; with confirm, hand it back to the operator.
		if !e.cfg.AutoApprove.RequireConfirm && from == store.ApprovalPending {
			e.setApproval(r, store.ApprovalApproving, store.ApprovalWaiting, "could not read the PR's status: "+err.Error())
			return err
		}
		e.d.Store.UpdateApproval(r.ID, store.ApprovalApproving, from, r.ApprovalNote) // release the claim
		return err
	}
	if d.HeadSHA != r.HeadSHA {
		e.setApproval(r, store.ApprovalApproving, store.ApprovalNo, fmt.Sprintf("superseded: PR head moved to %.7s", d.HeadSHA))
		return errors.New(r.ApprovalNote)
	}
	if dec := e.decide(r, d.PR); !dec.Eligible {
		state := store.ApprovalNo
		if dec.Waiting {
			state = store.ApprovalWaiting
		}
		e.setApproval(r, store.ApprovalApproving, state, dec.Summary())
		return fmt.Errorf("no longer meets the auto-approve rules: %s", dec.Summary())
	}

	body := marker
	msg, err := e.message(e.cfg.ApprovalMessage, r)
	if err != nil {
		e.d.Store.UpdateApproval(r.ID, store.ApprovalApproving, from, r.ApprovalNote) // release the claim
		return fmt.Errorf("approval_message: %w", err)
	}
	if msg != "" {
		body = msg + "\n" + marker
	}
	if err := e.d.Approve(ctx, r.Repo, r.Number, r.HeadSHA, body); err != nil {
		if github.IsClientError(err) {
			e.setApproval(r, store.ApprovalApproving, store.ApprovalFailed, err.Error())
		} else {
			e.setApproval(r, store.ApprovalApproving, store.ApprovalUnknown, err.Error()+"; it may have reached GitHub, so a checks before approving again")
		}
		return err
	}
	e.setApproval(r, store.ApprovalApproving, store.ApprovalApproved, "APPROVE posted")
	return nil
}

func manualApprovalMarker(headSHA string) string {
	return fmt.Sprintf("<!-- ghost-manual-approval:%s -->", headSHA)
}

// ApproveByHand approves a PR's commit headSHA because the operator asked,
// with or without a review behind it, so the auto-approve rules don't apply.
// It approves only that commit (the one the operator saw), never one Ghost
// already approved, and checks GitHub before retrying an approval whose
// result is unknown. The approval carries only a hidden marker:
// approval_message describes a review's outcome, and there may be none.
func (e *Engine) ApproveByHand(ctx context.Context, repo string, number int, headSHA string) error {
	ctx, done, err := e.op(ctx)
	if err != nil {
		return err
	}
	defer done()
	if why := e.DisabledAction(repo, github.EventApprove); why != "" {
		return errors.New(why)
	}
	d, err := e.d.GetPR(ctx, repo, number)
	if err != nil {
		return fmt.Errorf("could not read the PR: %w", err)
	}
	if d.State != "" && d.State != "OPEN" {
		return fmt.Errorf("the PR is %s", strings.ToLower(d.State))
	}
	if d.HeadSHA != headSHA {
		return fmt.Errorf("the PR has new commits (now at %.7s); press a again to approve them", d.HeadSHA)
	}
	prID, err := e.d.Store.UpsertPR(d.PR)
	if err != nil {
		return err
	}
	from, err := e.d.Store.ManualApproval(prID, headSHA)
	if err != nil {
		return err
	}
	switch from {
	case store.ApprovalApproved:
		return errors.New("you already approved this commit")
	case store.ApprovalApproving:
		return errors.New("this PR is already being approved")
	case store.ApprovalUnknown:
		if e.d.HasReview == nil {
			return errors.New("an earlier approval may have reached GitHub and Ghost cannot check, so it is not retried")
		}
	default:
		if done, err := e.d.Store.HeadApproved(prID, headSHA, 0); err != nil {
			return err
		} else if done {
			return errors.New("this commit is already approved by Ghost")
		}
	}
	ok, err := e.d.Store.ClaimManualApproval(prID, headSHA, from)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("this PR is already being approved")
	}
	e.notify()
	short := fmt.Sprintf("%.7s", headSHA)
	marker := manualApprovalMarker(headSHA)
	settle := func(state, kind, note string) {
		_ = e.d.Store.SetManualApproval(prID, headSHA, state, note)
		e.audit(prID, 0, kind, note)
	}

	if from == store.ApprovalUnknown {
		found, err := e.d.HasReview(ctx, repo, number, marker)
		if err != nil {
			_ = e.d.Store.SetManualApproval(prID, headSHA, store.ApprovalUnknown, "could not check GitHub: "+err.Error())
			return fmt.Errorf("could not check GitHub for the earlier approval: %w", err)
		}
		if found {
			settle(store.ApprovalApproved, "approved", "by you at "+short+" (found on GitHub from the earlier attempt; not approved again)")
			return nil
		}
	}
	if err := e.d.Approve(ctx, repo, number, headSHA, marker); err != nil {
		if github.IsClientError(err) {
			settle(store.ApprovalFailed, "approval failed", err.Error())
		} else {
			settle(store.ApprovalUnknown, "approval failed", err.Error()+"; it may have reached GitHub, so a checks before approving again")
		}
		return err
	}
	settle(store.ApprovalApproved, "approved", "by you at "+short)
	return nil
}
