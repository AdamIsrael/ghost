// Package engine runs reviews: it queues PRs from poll results, runs them
// with a bounded worker pool under the daily budget, and records everything.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/AdamIsrael/ghost/internal/agent"
	"github.com/AdamIsrael/ghost/internal/config"
	"github.com/AdamIsrael/ghost/internal/difflines"
	"github.com/AdamIsrael/ghost/internal/github"
	"github.com/AdamIsrael/ghost/internal/poller"
	"github.com/AdamIsrael/ghost/internal/preflight"
	"github.com/AdamIsrael/ghost/internal/secrets"
	"github.com/AdamIsrael/ghost/internal/store"
	"github.com/AdamIsrael/ghost/internal/workspace"
)

type Deps struct {
	Store         *store.Store
	GetPR         func(ctx context.Context, repo string, number int) (github.PRDetail, error)
	GetThreads    func(ctx context.Context, repo string, number int) ([]github.ReviewThread, bool, error)
	ReplyToThread func(ctx context.Context, repo string, number int, commentID int64, body string) error
	Checkout      func(ctx context.Context, repo string, number int, baseRef, headSHA string) (workspace.Workspace, func(), error)
	NewReviewer   func(name string, a config.Agent) (agent.Reviewer, error)
	PostReview    func(ctx context.Context, repo string, number int, p github.ReviewPost) (github.PostResult, error)
	HasReview     func(ctx context.Context, repo string, number int, marker string) (bool, error)
	Approve       func(ctx context.Context, repo string, number int, commitID, body string) error
	AddLabel      func(ctx context.Context, repo string, number int, label string) error
	Now           func() time.Time
	Log           *slog.Logger // receives every audit event; nil = discard
	// CheckLogins re-checks the gh and claude logins (preflight.Logins);
	// nil = never re-check. Logins are the startup results for them.
	CheckLogins func(ctx context.Context) []preflight.Result
	Logins      []preflight.Result
	// Refresh asks for the PR lists to be fetched again now; it must not
	// block. Called after Ghost posts a review or an approval, so the lists
	// show the PR's new state without waiting for the next poll. nil = off.
	Refresh func()
}

type Snapshot struct {
	SpendTodayUSD float64
	MaxDailyUSD   float64
	Running       int
	Queued        int
	Paused        bool
	BudgetPaused  bool               // reviews are queued but the daily budget is reached
	Logins        []preflight.Result // latest gh/claude login checks
	LoginHeld     bool               // a failed login holds new reviews
}

type PRState struct {
	Audit    []store.AuditEvent
	Latest   *store.Review
	Comments []agent.InlineComment // Latest's comments, decoded
	Threads  []ThreadRating        // Latest's thread ratings, decoded
	// ThreadsHold is whether a blocking open thread holds auto-approve:
	// auto-approve is on with no_blocking_comments set.
	ThreadsHold bool
	Waiting     string // why Latest, if queued, hasn't started; "" = it starts as soon as a worker takes it
}

// tick re-checks the queue (budget may have reset at midnight).
const tick = 30 * time.Second

type Engine struct {
	cfg     config.Config
	d       Deps
	polls   chan poller.Result
	wake    chan struct{}
	changes chan struct{}

	rereviewMu sync.Mutex     // serializes Rereview's check-then-enqueue
	viewsMu    sync.RWMutex   // guards cfg.Views
	recheckMu  sync.Mutex     // one approval recheck at a time, off the Run loop
	labelMu    sync.Mutex     // one label-adding batch at a time, off the Run loop
	checkMu    sync.Mutex     // one label-checking batch at a time, off the Run loop
	loginMu    sync.Mutex     // one login re-check at a time, off the Run loop
	wg         sync.WaitGroup // workers and rechecks; Run waits for them

	mu        sync.Mutex
	runCtx    context.Context     // set by Run; operator actions are tied to it
	stopping  bool                // Run is shutting down; no new tracked work
	unknownAt map[int64]time.Time // review ID → when its approval became unknown
	labelErr  map[int64]string    // PR ID → last label add/check failure audited
	paused    bool
	running   int
	logins    []preflight.Result // latest gh/claude login results
	loginsAt  time.Time          // when they were checked

	// postRetryDelays are the waits before re-posting a review after a
	// transient failure (5xx, network); GitHub is checked for the review's
	// marker first, so it's never posted twice.
	postRetryDelays []time.Duration
}

func New(cfg config.Config, d Deps) *Engine {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	return &Engine{
		cfg:       cfg,
		d:         d,
		polls:     make(chan poller.Result, 16),
		wake:      make(chan struct{}, 1),
		changes:   make(chan struct{}, 1),
		unknownAt: map[int64]time.Time{},
		logins:    append([]preflight.Result(nil), d.Logins...),
		loginsAt:  d.Now(),

		postRetryDelays: []time.Duration{5 * time.Second, 15 * time.Second},
		labelErr:        map[int64]string{},
	}
}

// Changes signals (coalesced) whenever engine state may have changed.
func (e *Engine) Changes() <-chan struct{} { return e.changes }

func (e *Engine) notify() {
	select {
	case e.changes <- struct{}{}:
	default:
	}
}

func (e *Engine) poke() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// HandlePoll hands a poll result to the engine without blocking. If the
// engine is busy the result is dropped; the next poll carries the same PRs.
func (e *Engine) HandlePoll(r poller.Result) {
	select {
	case e.polls <- r:
	default:
	}
}

// Run settles reviews a previous process left in flight, then processes
// poll results and runs reviews until ctx is cancelled. It returns once its
// workers have finished.
func (e *Engine) Run(ctx context.Context) {
	e.mu.Lock()
	e.runCtx = ctx
	e.mu.Unlock()
	if rs, err := e.d.Store.FailInterrupted(e.cfg.MaxCostPerReviewUSD); err == nil {
		for _, r := range rs {
			if r.State == store.Failed {
				e.audit(r.PRID, r.ID, "interrupted", fmt.Sprintf("ghost exited while this review was running; charged $%.2f (cost unknown). Press r to retry", r.CostUSD))
			} else {
				e.audit(r.PRID, r.ID, "post unknown", "ghost exited while posting; P checks GitHub before posting again")
			}
		}
	}
	for i := 0; i < e.cfg.MaxConcurrentReviews; i++ {
		e.wg.Add(1)
		go func() { defer e.wg.Done(); e.worker(ctx) }()
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	e.poke()
	for {
		select {
		case <-ctx.Done():
			e.mu.Lock()
			e.stopping = true // no wg.Add after this point
			e.mu.Unlock()
			e.wg.Wait() // let workers and operator actions finish before the store closes
			return
		case r := <-e.polls:
			// Label work calls GitHub; keep it off the loop. Adds and checks
			// run as separate batches so a slow add can't hold up reviews. If
			// a batch is still running, skip: nothing was recorded, so the
			// next poll produces the same jobs.
			e.maybeCheckLogins(ctx)
			adds, checks := splitLabelJobs(e.enqueue(r))
			e.startLabelBatch(ctx, &e.labelMu, adds)
			e.startLabelBatch(ctx, &e.checkMu, checks)
			// Rechecks may call GitHub; keep them off the loop. If one is
			// still running, skip: the next poll carries the same PRs.
			if e.recheckMu.TryLock() {
				e.wg.Add(1)
				go func(r poller.Result) {
					defer e.wg.Done()
					defer e.recheckMu.Unlock()
					e.recheckApprovals(ctx, r)
				}(r)
			}
		case <-t.C:
			e.poke()
			e.notify()
		}
	}
}

func (e *Engine) worker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.wake:
		}
		for ctx.Err() == nil {
			r := e.claim()
			if r == nil {
				break
			}
			e.poke() // let another worker claim the next one
			e.process(ctx, r)
		}
	}
}

func (e *Engine) view(name string) (config.View, bool) {
	e.viewsMu.RLock()
	defer e.viewsMu.RUnlock()
	for _, v := range e.cfg.Views {
		if v.Name == name {
			return v, true
		}
	}
	return config.View{}, false
}

// SetViews replaces the views the engine auto-reviews from.
func (e *Engine) SetViews(views []config.View) {
	e.viewsMu.Lock()
	e.cfg.Views = append([]config.View(nil), views...)
	e.viewsMu.Unlock()
}

func (e *Engine) enqueue(res poller.Result) []labelJob {
	v, ok := e.view(res.View)
	if !ok || !v.AutoReview || res.PRs == nil {
		return nil
	}
	if res.Query != "" && res.Query != v.Query {
		return nil // from before the view was edited: those PRs no longer match
	}
	agentName := v.Agent
	if agentName == "" {
		agentName = e.cfg.DefaultAgent
	}
	label := e.cfg.LabelFor(v)
	var jobs []labelJob
	created := false
	for _, pr := range res.PRs {
		if pr.IsDraft || pr.HeadSHA == "" {
			continue
		}
		prID, err := e.d.Store.UpsertPR(pr)
		if err != nil {
			continue
		}
		ok, job := e.gateLabel(prID, pr, label)
		if job != nil {
			job.view, job.query = v.Name, res.Query
			jobs = append(jobs, *job)
		}
		if !ok {
			continue
		}
		if e.enqueueAudited(prID, pr.HeadSHA, agentName, false,
			fmt.Sprintf("view %q, agent %s, commit %.7s", v.Name, agentName, pr.HeadSHA)) {
			created = true
		}
	}
	if created {
		e.poke()
		e.notify()
	}
	return jobs
}

// enqueueAudited inserts a review and its "queued" audit row under e.mu,
// which claim also holds, so no worker can start it (and audit "started")
// before "queued" is recorded.
func (e *Engine) enqueueAudited(prID int64, headSHA, agentName string, force bool, msg string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	id, ok, err := e.d.Store.EnqueueReview(prID, headSHA, agentName, force)
	if err != nil || !ok {
		return false
	}
	e.audit(prID, id, "queued", msg)
	// Only a PR's latest review may lead to an approval.
	if old, err := e.d.Store.SupersedeApprovals(prID, id, fmt.Sprintf("superseded by review #%d", id)); err == nil {
		for _, r := range old {
			e.audit(r.PRID, r.ID, "not approved", r.ApprovalNote)
		}
	}
	return true
}

func startOfDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// claim takes the next queued review if the engine isn't paused and the
// budget allows one more concurrent review at the per-review cap.
func (e *Engine) claim() *store.Review {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.paused {
		return nil
	}
	if _, held := e.loginHold(); held {
		return nil
	}
	spend, err := e.d.Store.SpendSince(startOfDay(e.d.Now()))
	if err != nil {
		return nil
	}
	if e.overBudget(spend) {
		return nil
	}
	r, err := e.d.Store.ClaimNext()
	if err != nil {
		// Transient store error: try again soon rather than at the next tick.
		time.AfterFunc(time.Second, e.poke)
		return nil
	}
	if r == nil {
		return nil
	}
	e.running++
	return r
}

func (e *Engine) process(ctx context.Context, r *store.Review) {
	defer func() {
		e.mu.Lock()
		e.running--
		e.mu.Unlock()
		e.notify()
		e.poke()
	}()
	e.audit(r.PRID, r.ID, "started", "agent "+r.Agent)
	e.notify()
	if err := e.review(ctx, r); err != nil {
		if ctx.Err() != nil {
			// Shutting down mid-run: the agent was killed without a cost
			// report, so charge the cap and don't retry automatically.
			r.State, r.Error = store.Failed, "interrupted: ghost exited while it was running"
			r.CostUSD = max(r.CostUSD, e.cfg.MaxCostPerReviewUSD)
			e.save(r)
			e.audit(r.PRID, r.ID, "interrupted", fmt.Sprintf("charged $%.2f (cost unknown). Press r to retry", r.CostUSD))
			return
		}
		r.State, r.Error = store.Failed, err.Error()
		e.save(r)
		e.audit(r.PRID, r.ID, "failed", fmt.Sprintf("%v (spent $%.2f)", err, r.CostUSD))
	}
}

func (e *Engine) review(ctx context.Context, r *store.Review) error {
	a, ok := e.cfg.Agents[r.Agent]
	if !ok {
		return fmt.Errorf("agent %q is no longer configured", r.Agent)
	}
	pr, err := e.d.GetPR(ctx, r.Repo, r.Number)
	if err != nil {
		return err
	}
	if pr.HeadSHA != r.HeadSHA {
		return fmt.Errorf("superseded: PR head moved to %.7s", pr.HeadSHA)
	}
	var threads []github.ReviewThread
	var truncated bool
	if e.d.GetThreads != nil {
		if threads, truncated, err = e.d.GetThreads(ctx, r.Repo, r.Number); err != nil {
			return err
		}
	}
	rendered, err := RenderPrompt(&e.cfg, r.Agent, pr)
	if err != nil {
		return err
	}
	reviewer, err := e.d.NewReviewer(r.Agent, a)
	if err != nil {
		return err
	}
	ws, cleanup, err := e.d.Checkout(ctx, r.Repo, r.Number, pr.BaseRef, pr.HeadSHA)
	if err != nil {
		return err
	}
	defer cleanup()

	// Read the diff before the agent runs: it decides which comments GitHub
	// will take inline, so the agent mustn't be able to influence it.
	lines := readDiffLines(ws.DiffPath)
	// Always written, even empty, so the agent never sees the threads part
	// of the contract without a file.
	threadsPath := filepath.Join(ws.ContextDir, "threads.txt")
	if err := writeThreads(threadsPath, threads, truncated); err != nil {
		return fmt.Errorf("writing review threads: %w", err)
	}
	r.Prompt = agent.BuildPrompt(rendered, ws.DiffPath, ws.CommitsPath, threadsPath)
	res, err := reviewer.Review(ctx, agent.ReviewRequest{
		Dir: ws.Dir, ContextDir: ws.ContextDir, Prompt: r.Prompt, MaxCostUSD: e.cfg.MaxCostPerReviewUSD,
	})
	r.CostUSD = res.CostUSD
	if err != nil {
		return err
	}
	res.Comments = markOutsideDiff(res.Comments, lines)
	comments, err := json.Marshal(res.Comments)
	if err != nil {
		return err
	}
	ratings, err := rateThreads(threads, res.Threads)
	if err != nil {
		return err
	}
	rated, err := json.Marshal(ratings)
	if err != nil {
		return err
	}
	verdict, note := enforceVerdict(string(res.Verdict), ratings)
	// The note explains a request for changes, so post adds it only when the
	// review goes up as one.
	r.Verdict, r.Summary, r.VerdictNote, r.Comments, r.Threads = verdict, res.Summary, note, string(comments), string(rated)
	auditVerdict := func() {
		if note != "" {
			e.audit(r.PRID, r.ID, "verdict changed", fmt.Sprintf("agent said %s, now %s: %s", res.Verdict, verdict, note))
		}
	}

	if found := secrets.Scan(reviewText(r.Summary, res.Comments)); len(found) > 0 {
		r.State, r.Error = store.Blocked, "possible secret in review: "+secrets.Kinds(found)
		e.save(r)
		auditVerdict()
		e.audit(r.PRID, r.ID, "blocked", r.Error+"; it will not be posted")
		return nil
	}
	r.State = store.Ready
	e.save(r)
	auditVerdict()
	e.audit(r.PRID, r.ID, "reviewed", fmt.Sprintf("%s, %d comments, $%.2f", verdict, len(res.Comments), res.CostUSD))
	if e.cfg.PostMode == "auto" {
		_, _ = e.post(ctx, r, "") // a failed post leaves it ready; audited by post
		return nil
	}
	e.audit(r.PRID, r.ID, "ready to post", "press P to post it")
	return nil
}

// readDiffLines parses the reviewed diff; nil if it can't be read.
func readDiffLines(path string) difflines.Map {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return difflines.Parse(string(data))
}

// markOutsideDiff returns a copy of comments with lines GitHub won't accept
// inline (not on the new side of the reviewed diff) flagged. Ghost decides,
// not the agent. With no diff (nil), nothing is flagged and GitHub decides
// when posting. It copies so it never writes to the reviewer's result.
func markOutsideDiff(comments []agent.InlineComment, lines difflines.Map) []agent.InlineComment {
	out := make([]agent.InlineComment, len(comments))
	copy(out, comments)
	for i, c := range out {
		out[i].OutsideDiff = lines != nil && !lines.Has(c.Path, c.Line)
	}
	return out
}

func reviewText(summary string, comments []agent.InlineComment) string {
	var b strings.Builder
	b.WriteString(summary)
	for _, c := range comments {
		b.WriteString("\n" + c.Path + "\n" + c.Body)
	}
	return b.String()
}

func (e *Engine) save(r *store.Review) { _ = e.d.Store.SaveReview(r) }

func (e *Engine) audit(prID, reviewID int64, kind, msg string) {
	_ = e.d.Store.AddAudit(prID, reviewID, kind, msg)
	e.logAudit(prID, reviewID, kind, msg)
	e.notify()
	if (kind == "posted" || kind == "approved") && e.d.Refresh != nil {
		e.d.Refresh() // the PR changed on GitHub
	}
}

// logAudit mirrors an audit event to the log file in full, with the PR it's
// about: the TUI's audit trail cuts long messages to the pane width.
func (e *Engine) logAudit(prID, reviewID int64, kind, msg string) {
	ref, err := e.d.Store.PRRef(prID)
	if err != nil {
		ref = fmt.Sprintf("pr-id-%d", prID)
	}
	attrs := []any{"pr", ref}
	if reviewID != 0 {
		attrs = append(attrs, "review", reviewID)
	}
	if msg != "" {
		attrs = append(attrs, "detail", msg)
	}
	e.d.Log.Log(context.Background(), auditLogLevel(kind, msg), kind, attrs...)
}

// auditLogLevel grades audit events for the log: failures are errors,
// outcomes that may need a look are warnings, everything else (including the
// routine "superseded" on every new push) is information.
func auditLogLevel(kind, msg string) slog.Level {
	switch {
	case strings.Contains(kind, "failed"), kind == "blocked":
		return slog.LevelError
	case kind == "not approved" && strings.HasPrefix(msg, "superseded"):
		return slog.LevelInfo
	case kind == "interrupted", kind == "post unknown", kind == "not approved", kind == "opted out":
		return slog.LevelWarn
	}
	return slog.LevelInfo
}

// TogglePause stops or resumes starting new reviews and returns the new state.
func (e *Engine) TogglePause() bool {
	e.mu.Lock()
	e.paused = !e.paused
	paused := e.paused
	e.mu.Unlock()
	if !paused {
		e.poke()
	}
	e.notify()
	return paused
}

func (e *Engine) Snapshot() Snapshot {
	spend, _ := e.d.Store.SpendSince(startOfDay(e.d.Now()))
	queued, _ := e.d.Store.CountState(store.Queued)
	e.mu.Lock()
	defer e.mu.Unlock()
	// Computed live (same test as claim) so the flag can never go stale.
	budget := !e.paused && queued > 0 && e.overBudget(spend)
	return Snapshot{
		SpendTodayUSD: spend, MaxDailyUSD: e.cfg.MaxDailyCostUSD,
		Running: e.running, Queued: queued, Paused: e.paused, BudgetPaused: budget,
		Logins: append([]preflight.Result(nil), e.logins...), LoginHeld: e.loginHeldReason() != "",
	}
}

// PRState returns a PR's recent audit trail and latest review.
func (e *Engine) PRState(repo string, number int) PRState {
	st := PRState{ThreadsHold: e.cfg.AutoApprove.Enabled && e.cfg.AutoApprove.NoBlockingComments}
	st.Audit, _ = e.d.Store.Audit(repo, number, 20)
	st.Latest, _ = e.d.Store.LatestReview(repo, number)
	if st.Latest != nil {
		_ = json.Unmarshal([]byte(st.Latest.Comments), &st.Comments)
		_ = json.Unmarshal([]byte(st.Latest.Threads), &st.Threads)
		if st.Latest.State == store.Queued {
			st.Waiting = e.waitReason()
		}
	}
	return st
}

// op ties an operator action (post, approve) to the engine: it is cancelled
// when the engine stops, and Run waits for it before returning.
func (e *Engine) op(ctx context.Context) (context.Context, func(), error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stopping {
		return nil, nil, errors.New("ghost is shutting down")
	}
	if e.runCtx == nil { // engine not running (e.g. called directly in tests)
		return ctx, func() {}, nil
	}
	e.wg.Add(1)
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(e.runCtx, cancel)
	return ctx, func() {
		stop()
		cancel()
		e.wg.Done()
	}, nil
}

// overBudget reports whether one more review at the per-review cap would
// pass today's budget, given spend so far. The caller holds e.mu.
func (e *Engine) overBudget(spend float64) bool {
	return spend+float64(e.running+1)*e.cfg.MaxCostPerReviewUSD > e.cfg.MaxDailyCostUSD
}

// waitReason says why a queued review can't start now, using the same tests
// as claim; "" means a worker will take it right away.
func (e *Engine) waitReason() string {
	spend, err := e.d.Store.SpendSince(startOfDay(e.d.Now()))
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case e.paused:
		return "Ghost is paused (press p to resume)"
	case e.loginHeldReason() != "":
		return e.loginHeldReason()
	case err == nil && e.overBudget(spend):
		return fmt.Sprintf("today's budget is reached ($%.2f of $%.2f spent; a review can cost up to $%.2f)",
			spend, e.cfg.MaxDailyCostUSD, e.cfg.MaxCostPerReviewUSD)
	case e.running >= e.cfg.MaxConcurrentReviews:
		return fmt.Sprintf("the max_concurrent_reviews limit (%d) is reached", e.cfg.MaxConcurrentReviews)
	}
	return ""
}
