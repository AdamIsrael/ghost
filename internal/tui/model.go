// Package tui renders Ghost's terminal interface.
package tui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/AdamIsrael/ghost/internal/agent"
	"github.com/AdamIsrael/ghost/internal/config"
	"github.com/AdamIsrael/ghost/internal/engine"
	"github.com/AdamIsrael/ghost/internal/github"
	"github.com/AdamIsrael/ghost/internal/poller"
	"github.com/AdamIsrael/ghost/internal/prbody"
	"github.com/AdamIsrael/ghost/internal/preflight"
	"github.com/AdamIsrael/ghost/internal/store"
	"github.com/AdamIsrael/ghost/internal/theme"
)

type Options struct {
	Views           []config.View
	MaxDailyCostUSD float64
	Checks          []preflight.Result
	Results         <-chan poller.Result // nil when polling is disabled
	PollNow         func()
	PollDisabled    string // why polling is off; shown in empty lists
	OpenURL         func(string) error
	Engine          Engine                    // nil: browse only
	SaveViews       func([]config.View) error // persists views; nil disables n/e/d
	Theme           string                    // config theme; "" = dark
	NoColor         bool                      // NO_COLOR set: force mono
	ConfigPath      string                    // shown when suggesting a theme setting
	Themes          *theme.Registry           // available themes; nil = built-ins only
	Agents          []string                  // agent names for the view form
	ReviewLabel     string                    // review_label: the view form's default
	MaxPRsPerView   int                       // max_prs_per_view: the view form's default
	Log             *slog.Logger              // receives errors in full; nil = discard
	LogPath         string                    // where Log writes, shown in the audit trail; "" = no log
	ActiveView      string                    // view to start on (e.g. ghost review's one-off tab)
	Flash           string                    // message to show at startup
}

// Engine is what the TUI needs from the review engine.
type Engine interface {
	HandlePoll(poller.Result)
	Snapshot() engine.Snapshot
	PRState(repo string, number int) engine.PRState
	Rereview(github.PR) error
	PostPending(ctx context.Context, repo string, number int, reviewID int64, event string) (string, error)
	ApprovalBlockers(ctx context.Context, repo string, number int, reviewID int64) ([]string, error)
	TogglePause() bool
	Changes() <-chan struct{}
	Approve(ctx context.Context, repo string, number int) error
	ApproveByHand(ctx context.Context, repo string, number int, headSHA string) error
	// DisabledAction says why event may not be used on repo's PRs ("" = it may).
	DisabledAction(repo, event string) string
}

// pane is the part of the screen the arrow keys act on.
type pane int

const (
	paneList pane = iota
	paneDetail
)

type Model struct {
	opts     Options
	active   int
	cursor   int
	prs      map[string][]github.PR
	more     map[string]bool // view → GitHub has more matches than it fetched
	errs     map[string]error
	lastPoll time.Time
	flash    string
	width    int
	height   int
	snap     engine.Snapshot // cached; refreshed on updates, never in View
	prState  engine.PRState  // selected PR's state, cached likewise

	// focus is the pane up/down/PgUp/PgDn act on; detailScroll is how far
	// the details pane is scrolled, reset whenever the selection changes.
	focus        pane
	detailScroll int

	themes    *theme.Registry
	palette   theme.Palette
	sty       styles
	autoTheme bool // follow the terminal background until t is pressed

	views          []config.View // owned copy; edited with n/e/d
	form           *viewForm
	confirmDelete  string         // name of the view awaiting y/n
	confirmApprove *github.PR     // PR awaiting y/n to approve by hand
	confirmPost    *postChoice    // review awaiting c/r/a to post
	approveAnyway  *approveAnyway // approve-on-post awaiting y/n over what would hold it

	// PR descriptions, rendered off the UI thread (goldmark can take
	// seconds on hostile input) and kept per body and width.
	bodies    map[bodyKey][]prbody.Line
	rendering map[bodyKey]bool
}

type bodyKey struct {
	body  string
	width int
}

type bodyMsg struct {
	key   bodyKey
	lines []prbody.Line
}

// maxBodies bounds the rendered-description cache; it is emptied when full.
const maxBodies = 64

type resultMsg poller.Result

type openedMsg struct{ err error }

type changeMsg struct{}

type engineDoneMsg struct {
	what string
	pr   string // owner/repo#N the action was on
	err  error
	ok   string // flash on success; "" clears it
}

func waitForChange(e Engine) tea.Cmd {
	if e == nil {
		return nil
	}
	ch := e.Changes()
	return func() tea.Msg {
		if _, ok := <-ch; !ok {
			return nil
		}
		return changeMsg{}
	}
}

func New(o Options) Model {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	m := Model{opts: o, prs: map[string][]github.PR{}, more: map[string]bool{}, errs: map[string]error{},
		views: append([]config.View(nil), o.Views...), bodies: map[bodyKey][]prbody.Line{}, rendering: map[bodyKey]bool{}}
	m.themes = o.Themes
	if m.themes == nil {
		m.themes, _ = theme.Load("") // built-ins are embedded and tested
	}
	p, auto := resolvePalette(o, m.themes)
	m.setPalette(p)
	m.autoTheme = auto
	for i, v := range m.views {
		if v.Name == o.ActiveView {
			m.active = i
		}
	}
	m.flash = o.Flash
	return m
}

// resolvePalette picks the starting theme: mono under NO_COLOR, a neutral
// palette for "auto" (until the terminal reports its background), the named
// theme, or dark.
func resolvePalette(o Options, themes *theme.Registry) (theme.Palette, bool) {
	if o.NoColor {
		// Literal, not themes.Get: a user mono.toml must not bring color back.
		return theme.Palette{ID: "mono", Name: "Mono"}, false
	}
	if o.Theme == "auto" {
		return theme.Palette{ID: "auto", Name: "Auto"}, true
	}
	if p, ok := themes.Get(o.Theme); ok {
		return p, false
	}
	p, _ := themes.Get("dark")
	return p, false
}

func (m *Model) setPalette(p theme.Palette) {
	m.palette, m.sty = p, newStyles(p)
}

func (m Model) Init() tea.Cmd {
	var bg tea.Cmd
	if m.autoTheme {
		bg = tea.RequestBackgroundColor
	}
	return tea.Batch(waitForResult(m.opts.Results), waitForChange(m.opts.Engine), bg)
}

func waitForResult(ch <-chan poller.Result) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		r, ok := <-ch
		if !ok {
			return nil
		}
		return resultMsg(r)
	}
}

func (m Model) currentView() (config.View, bool) {
	if len(m.views) == 0 {
		return config.View{}, false
	}
	return m.views[m.active], true
}

func (m Model) currentPRs() []github.PR {
	v, ok := m.currentView()
	if !ok {
		return nil
	}
	return m.prs[v.Name]
}

func (m Model) selectedPR() *github.PR {
	prs := m.currentPRs()
	if m.cursor < 0 || m.cursor >= len(prs) {
		return nil
	}
	return &prs[m.cursor]
}

func (m *Model) clampCursor() {
	if n := len(m.currentPRs()); m.cursor >= n {
		m.cursor = max(n-1, 0)
	}
}

// Update handles msg, then refreshes cached engine state for messages that
// can change it, so View never touches the database.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	nm, ok := next.(Model)
	if !ok {
		return next, cmd
	}
	switch msg.(type) {
	case tea.WindowSizeMsg, resultMsg, changeMsg, engineDoneMsg, tea.KeyPressMsg:
		nm.refresh()
	}
	if c := nm.renderBody(); c != nil {
		cmd = tea.Batch(cmd, c)
	}
	return nm, cmd
}

// renderBody starts rendering the selected PR's description at the detail
// pane's width, unless it's done or under way.
func (m *Model) renderBody() tea.Cmd {
	pr, w := m.selectedPR(), m.detailWidth()
	if pr == nil || m.form != nil || w < minDetailWidth {
		return nil
	}
	key := bodyKey{pr.Body, w}
	if _, ok := m.bodies[key]; ok || m.rendering[key] {
		return nil
	}
	m.rendering[key] = true
	return func() tea.Msg { return bodyMsg{key, prbody.Render(clean(key.body), key.width)} }
}

// detailFocused reports whether the arrow keys scroll the details pane: it
// has focus and is on screen.
func (m Model) detailFocused() bool {
	return m.focus == paneDetail && m.detailWidth() >= minDetailWidth
}

// page is how far PgUp/PgDn move in the focused pane: the body height, less
// the details pane's "↓ N more" row when it has focus.
func (m Model) page() int {
	h := m.height - 2
	if m.detailFocused() {
		h--
	}
	return max(h, 1)
}

// move scrolls the details pane by delta lines when it has focus, and moves
// the PR cursor otherwise (starting the new PR's details at the top).
func (m *Model) move(delta int) {
	if m.detailFocused() {
		limit := maxDetailScroll(len(m.detailContent()), m.height-2)
		m.detailScroll = min(max(m.detailScroll+delta, 0), limit)
		return
	}
	c := min(max(m.cursor+delta, 0), max(len(m.currentPRs())-1, 0))
	if c != m.cursor {
		m.cursor, m.detailScroll = c, 0
	}
}

// detailContent is every line of the selected PR's details pane at its
// current width, as render draws it.
func (m Model) detailContent() []string {
	pr := m.selectedPR()
	var desc []prbody.Line
	ready := false
	if pr != nil {
		desc, ready = m.bodies[bodyKey{pr.Body, m.detailWidth()}]
	}
	return m.sty.detailLines(pr, m.prState, desc, ready, m.opts.LogPath, time.Now(), m.detailWidth())
}

func (m Model) detailWidth() int { return m.width - max(m.width*2/5, 20) - 1 }

func (m *Model) refresh() {
	if m.opts.Engine == nil {
		return
	}
	m.snap = m.opts.Engine.Snapshot()
	m.prState = engine.PRState{}
	if pr := m.selectedPR(); pr != nil {
		m.prState = m.opts.Engine.PRState(pr.Repo, pr.Number)
	}
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case resultMsg:
		v, known := m.viewNamed(msg.View)
		if !known || (msg.Query != "" && msg.Query != v.Query) {
			// From a view since deleted, or from before it was edited (the
			// new query's result follows): don't keep or log it.
			return m, waitForResult(m.opts.Results)
		}
		if m.opts.Engine != nil {
			m.opts.Engine.HandlePoll(poller.Result(msg))
		}
		if msg.Err == nil || msg.PRs != nil {
			m.lastPoll = msg.At // a failed poll doesn't count as polled
		}
		m.logPoll(msg)
		if msg.Err != nil {
			m.errs[msg.View] = msg.Err
		} else {
			delete(m.errs, msg.View)
		}
		before := m.selectedPR()
		// A failed poll (error, no PRs) keeps the last good results.
		if msg.Err == nil || msg.PRs != nil {
			// Non-nil marks the view as polled, so an empty result reads
			// "no PRs match" instead of "Loading…".
			prs := msg.PRs
			if prs == nil {
				prs = []github.PR{}
			}
			m.prs[msg.View] = prs
			m.more[msg.View] = msg.Truncated
		}
		m.clampCursor()
		// The cursor is an index, so a reordered or shrunk view can put a
		// different PR under it: show that PR from the top, header first.
		if after := m.selectedPR(); before == nil || after == nil || before.Repo != after.Repo || before.Number != after.Number {
			m.detailScroll = 0
		}
		return m, waitForResult(m.opts.Results)
	case changeMsg:
		return m, waitForChange(m.opts.Engine)
	case bodyMsg:
		delete(m.rendering, msg.key)
		if len(m.bodies) >= maxBodies {
			clear(m.bodies)
		}
		m.bodies[msg.key] = msg.lines
	case blockersMsg:
		m.flash = ""
		if m.confirmPost != nil || m.confirmApprove != nil || m.approveAnyway != nil || m.confirmDelete != "" || m.form != nil {
			return m, nil // another prompt opened meanwhile; these reasons may be stale
		}
		if msg.err != nil {
			m.flash = "approve: " + msg.err.Error()
			return m, nil
		}
		if len(msg.reasons) == 0 {
			return m, m.postAs(msg.pr, msg.reviewID, github.EventApprove)
		}
		m.approveAnyway = &approveAnyway{pr: msg.pr, reviewID: msg.reviewID, reasons: msg.reasons}
		return m, nil
	case engineDoneMsg:
		m.flash = msg.ok
		if msg.err != nil {
			m.opts.Log.Error(msg.what+" failed", "pr", msg.pr, "err", msg.err)
			m.flash = msg.err.Error()
			if !strings.HasPrefix(m.flash, msg.what+":") {
				m.flash = msg.what + ": " + m.flash
			}
		}
	case openedMsg:
		m.flash = ""
		if msg.err != nil {
			m.opts.Log.Error("open failed", "err", msg.err)
			m.flash = "open failed: " + msg.err.Error()
		}
	case tea.BackgroundColorMsg:
		if m.autoTheme {
			name := "dark"
			if !msg.IsDark() {
				name = "light"
			}
			if p, ok := m.themes.Get(name); ok {
				m.setPalette(p)
			}
		}
	case tea.PasteMsg:
		if m.form != nil {
			f, cmd := m.form.paste(msg)
			m.form = &f
			return m, cmd
		}
	case tea.KeyPressMsg:
		switch {
		case m.form != nil:
			return m.handleFormKey(msg)
		case m.confirmDelete != "":
			return m.handleConfirmKey(msg.String())
		case m.confirmApprove != nil:
			return m.handleApproveKey(msg.String())
		case m.confirmPost != nil:
			return m.handlePostKey(msg.String())
		case m.approveAnyway != nil:
			return m.handleApproveAnywayKey(msg.String())
		}
		return m.handleKey(msg.String())
	}
	return m, nil
}

func (m Model) handleKey(k string) (tea.Model, tea.Cmd) {
	n := len(m.views)
	switch k {
	case "q", "ctrl+c":
		return m, tea.Quit
	case "tab":
		if n > 0 {
			m.active, m.cursor, m.detailScroll = (m.active+1)%n, 0, 0
		}
	case "shift+tab":
		if n > 0 {
			m.active, m.cursor, m.detailScroll = (m.active-1+n)%n, 0, 0
		}
	case "right", "l":
		if m.detailWidth() >= minDetailWidth {
			m.focus = paneDetail
		}
	case "left", "h":
		m.focus = paneList
	case "down", "j":
		m.move(1)
	case "up", "k":
		m.move(-1)
	case "pgdown":
		m.move(m.page())
	case "pgup":
		m.move(-m.page())
	case "R":
		switch {
		case m.opts.PollNow != nil:
			m.opts.PollNow()
		case m.opts.PollDisabled != "":
			m.flash = m.opts.PollDisabled
		default:
			m.flash = "polling is not running"
		}
	case "r":
		pr := m.selectedPR()
		if pr == nil || m.opts.Engine == nil {
			return m, nil
		}
		e, p := m.opts.Engine, *pr
		ref := fmt.Sprintf("%s#%d", p.Repo, p.Number)
		return m, func() tea.Msg {
			if err := e.Rereview(p); err != nil {
				return engineDoneMsg{what: "re-review", pr: ref, err: err}
			}
			ok := "review queued for " + ref
			if w := e.PRState(p.Repo, p.Number).Waiting; w != "" {
				ok += "; waiting: " + w
			}
			return engineDoneMsg{what: "re-review", pr: ref, ok: ok}
		}
	case "P":
		pr := m.selectedPR()
		if pr == nil || m.opts.Engine == nil {
			return m, nil
		}
		// A ready review asks which type to post as. Anything else (a post
		// whose result is unknown, or nothing to post) goes straight to the
		// engine, which retries with the first attempt's type or says why not.
		if l := m.opts.Engine.PRState(pr.Repo, pr.Number).Latest; l != nil && l.State == store.Ready {
			c := &postChoice{pr: *pr, reviewID: l.ID, def: defaultEvent(l.Verdict), disabled: map[string]string{}}
			for _, ev := range []string{github.EventRequestChanges, github.EventApprove} {
				if why := m.opts.Engine.DisabledAction(pr.Repo, ev); why != "" {
					c.disabled[ev] = why
				}
			}
			if c.disabled[c.def] != "" {
				c.def = github.EventComment
			}
			m.confirmPost = c
			return m, nil
		}
		return m, m.postAs(*pr, 0, "")
	case "p":
		if m.opts.Engine != nil {
			m.opts.Engine.TogglePause()
		}
	case "a":
		pr := m.selectedPR()
		if pr == nil || m.opts.Engine == nil {
			return m, nil
		}
		e, repo, n := m.opts.Engine, pr.Repo, pr.Number
		if why := e.DisabledAction(repo, github.EventApprove); why != "" {
			m.flash = why
			return m, nil
		}
		if l := e.PRState(repo, n).Latest; l == nil || (l.Approval != store.ApprovalPending && l.Approval != store.ApprovalUnknown) {
			// No review is waiting for approval: approve by hand, after a y.
			p := *pr
			m.confirmApprove = &p
			return m, nil
		}
		ref := fmt.Sprintf("%s#%d", repo, n)
		return m, func() tea.Msg {
			if err := e.Approve(context.Background(), repo, n); err != nil {
				return engineDoneMsg{what: "approve", pr: ref, err: err}
			}
			return engineDoneMsg{what: "approve", pr: ref, ok: "approved " + ref}
		}
	case "t":
		if m.opts.NoColor {
			m.flash = "NO_COLOR is set, so colors are off; unset it to use themes"
			return m, nil
		}
		ids := m.themes.IDs()
		next := ids[(slices.Index(ids, m.palette.ID)+1)%len(ids)]
		p, _ := m.themes.Get(next)
		m.setPalette(p)
		m.autoTheme = false
		where := m.opts.ConfigPath
		if where == "" {
			where = "config.toml"
		}
		m.flash = fmt.Sprintf(`theme: %s (add theme = "%s" to %s to keep it)`, next, next, where)
	case "n":
		if m.opts.SaveViews == nil {
			m.flash = "view editing is unavailable"
			return m, nil
		}
		f := newViewForm(config.View{}, "", m.opts.Agents, m.opts.ReviewLabel, m.opts.MaxPRsPerView)
		m.form = &f
	case "e", "d":
		v, ok := m.currentView()
		switch {
		case !ok:
		case m.opts.SaveViews == nil:
			m.flash = "view editing is unavailable"
		case v.Source == "config.toml":
			m.flash = fmt.Sprintf("view %q is defined in config.toml; edit it there", v.Name)
		case v.Source == "session":
			m.flash = fmt.Sprintf("%q is a one-off review tab (ghost review); it isn't saved and goes away when Ghost exits", v.Name)
		case k == "e":
			f := newViewForm(v, v.Name, m.opts.Agents, m.opts.ReviewLabel, m.opts.MaxPRsPerView)
			m.form = &f
		default:
			m.confirmDelete = v.Name
		}
	case "o", "enter":
		pr := m.selectedPR()
		if pr == nil || m.opts.OpenURL == nil {
			return m, nil
		}
		url, open := pr.URL, m.opts.OpenURL
		return m, func() tea.Msg { return openedMsg{err: open(url)} }
	}
	return m, nil
}

func (m Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.BackgroundColor, v.ForegroundColor = m.sty.background, m.sty.foreground
	return v
}

// logPoll records a view's poll problem in full when it first appears or
// changes, and its recovery, so a view failing every poll logs once.
func (m Model) logPoll(r resultMsg) {
	prev := m.errs[r.View]
	switch {
	case r.Err != nil && (prev == nil || prev.Error() != r.Err.Error()):
		if r.PRs != nil {
			m.opts.Log.Warn("poll warning", "view", r.View, "query", r.Query, "err", r.Err)
		} else {
			m.opts.Log.Error("poll failed", "view", r.View, "query", r.Query, "err", r.Err)
		}
	case r.Err == nil && prev != nil:
		m.opts.Log.Info("poll recovered", "view", r.View)
	}
}

// CurrentView returns the view whose tab is selected.
func (m Model) CurrentView() (config.View, bool) { return m.currentView() }

func (m Model) emptyMessage() string {
	v, ok := m.currentView()
	switch {
	case !ok:
		return "No views configured. Add a [[view]] to config.toml."
	case m.opts.PollDisabled != "":
		return m.opts.PollDisabled
	case m.prs[v.Name] == nil:
		return "Loading…"
	case m.errs[v.Name] != nil:
		// GitHub can return nothing because of access (e.g. SAML SSO) and
		// say why; show that instead of implying nothing matches.
		return "No pull requests: " + cleanLine(m.errs[v.Name].Error())
	default:
		return "No pull requests match this view."
	}
}

func (m Model) statusErr() string {
	if m.confirmDelete != "" {
		return fmt.Sprintf("Delete view %q? y/n", m.confirmDelete)
	}
	if p := m.confirmApprove; p != nil {
		return approvePrompt(*p)
	}
	if c := m.confirmPost; c != nil {
		choices := "c comment"
		if c.disabled[github.EventRequestChanges] == "" {
			choices += " · r request changes"
		}
		if c.disabled[github.EventApprove] == "" {
			choices += " · a approve"
		}
		return fmt.Sprintf("Post %s#%d as: %s (enter: %s) · esc cancel", c.pr.Repo, c.pr.Number, choices, eventLabel[c.def])
	}
	if a := m.approveAnyway; a != nil {
		return fmt.Sprintf("⚠ %s — approve %s#%d anyway? y/n", strings.Join(a.reasons, " · "), a.pr.Repo, a.pr.Number)
	}
	if m.flash != "" {
		return m.flash
	}
	// A view that failed outright outranks a warning.
	var warning string
	for _, v := range m.views {
		err := m.errs[v.Name]
		if err == nil {
			continue
		}
		// Hidden PRs and access-blocked searches are warnings: they repeat
		// every poll, so they mustn't mask a real failure in another view.
		var pe *github.PartialError
		var be *github.SearchBlockedError
		if !errors.As(err, &pe) && !errors.As(err, &be) {
			return fmt.Sprintf("%s: %v", v.Name, err)
		}
		if warning == "" {
			warning = fmt.Sprintf("%s: %v", v.Name, err)
		}
	}
	return warning
}

const minDetailWidth = 30

func (m Model) render() string {
	if m.width <= 0 || m.height <= 0 {
		return "Loading…"
	}
	counts := map[string]int{}
	for name, prs := range m.prs {
		counts[name] = len(prs)
	}
	top := m.sty.renderFilterBar(m.views, m.active, counts, m.more, m.width)
	si := statusInfo{
		MaxDailyUSD: m.opts.MaxDailyCostUSD,
		LastPoll:    m.lastPoll,
		Err:         m.statusErr(),
		Checks:      m.opts.Checks,
	}
	st := m.prState
	if m.opts.Engine != nil {
		snap := m.snap
		si.SpendUSD, si.MaxDailyUSD = snap.SpendTodayUSD, snap.MaxDailyUSD
		si.Running, si.Queued, si.Paused, si.BudgetPaused = snap.Running, snap.Queued, snap.Paused, snap.BudgetPaused
		si.Checks = latestChecks(si.Checks, snap.Logins)
	}
	bottom := m.sty.renderStatusBar(si, m.width)
	bodyH := m.height - 2
	if bodyH < 1 {
		return top
	}
	if m.form != nil {
		return lipgloss.JoinVertical(lipgloss.Left, top, m.form.render(m.sty, m.width, bodyH), bottom)
	}

	listW := max(m.width*2/5, 20)
	detailW := m.detailWidth()
	if detailW < minDetailWidth {
		list := m.sty.renderList(m.currentPRs(), m.cursor, m.width, bodyH, m.emptyMessage(), true)
		return lipgloss.JoinVertical(lipgloss.Left, top, list, bottom)
	}
	list := m.sty.renderList(m.currentPRs(), m.cursor, listW, bodyH, m.emptyMessage(), !m.detailFocused())
	// The focused pane shows in the divider: heavy and in the heading color
	// while the details pane has focus.
	bar, sepStyle := "│", m.sty.border
	if m.detailFocused() {
		bar, sepStyle = "┃", m.sty.heading
	}
	sep := strings.TrimSuffix(strings.Repeat(bar+"\n", bodyH), "\n")
	var desc []prbody.Line
	ready := false
	if pr := m.selectedPR(); pr != nil {
		desc, ready = m.bodies[bodyKey{pr.Body, detailW}]
	}
	detail := m.sty.renderDetail(m.selectedPR(), st, desc, ready, m.opts.LogPath, time.Now(), m.detailScroll, detailW, bodyH)
	body := lipgloss.JoinHorizontal(lipgloss.Top, list, sepStyle.Render(sep), detail)
	return lipgloss.JoinVertical(lipgloss.Left, top, body, bottom)
}

func (m Model) handleFormKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "ctrl+c" {
		return m, tea.Quit
	}
	f, act, cmd := m.form.update(msg)
	switch act {
	case formCancel:
		m.form = nil
		return m, nil
	case formSave:
		v := f.view()
		v.Source = config.ViewsFileName
		views := append([]config.View(nil), m.views...)
		idx := -1
		for i := range views {
			if f.editing != "" && views[i].Name == f.editing {
				views[i], idx = v, i
			}
		}
		if idx < 0 { // new view (or the edited one vanished): add it
			views = append(views, v)
			idx = len(views) - 1
		}
		if err := m.opts.SaveViews(views); err != nil {
			m.opts.Log.Error("save view failed", "view", v.Name, "err", err)
			f.err = err.Error()
			m.form = &f
			return m, nil
		}
		m.views, m.form = views, nil
		m.forgetGoneViews(f.editing)
		m.active, m.cursor, m.detailScroll = idx, 0, 0
		m.flash = ""
		if v.AutoReview {
			m.flash = fmt.Sprintf("saved %q; auto-review is on, so matching PRs will be reviewed (and charged) from now on", v.Name)
		}
		return m, nil
	}
	m.form = &f
	return m, cmd
}

// approvePrompt asks to approve p by hand, naming the commit and anything
// that would stop an automatic approval.
func approvePrompt(p github.PR) string {
	var warn []string
	switch p.CIState {
	case "FAILURE", "ERROR":
		warn = append(warn, "CI failing")
	case "PENDING", "EXPECTED":
		warn = append(warn, "CI pending")
	}
	if p.IsDraft {
		warn = append(warn, "draft")
	}
	if p.ReviewDecision == "CHANGES_REQUESTED" {
		warn = append(warn, "changes requested")
	}
	q := fmt.Sprintf("Approve %s#%d at %.7s on GitHub?", p.Repo, p.Number, p.HeadSHA)
	if len(warn) > 0 {
		q += " (" + strings.Join(warn, ", ") + ")"
	}
	return q + " y/n"
}

func (m Model) handleApproveKey(k string) (tea.Model, tea.Cmd) {
	p := *m.confirmApprove
	m.confirmApprove = nil
	if k != "y" || m.opts.Engine == nil {
		return m, nil
	}
	e, ref := m.opts.Engine, fmt.Sprintf("%s#%d", p.Repo, p.Number)
	m.flash = "approving " + ref + "…"
	return m, func() tea.Msg {
		if err := e.ApproveByHand(context.Background(), p.Repo, p.Number, p.HeadSHA); err != nil {
			return engineDoneMsg{what: "approve", pr: ref, err: err}
		}
		return engineDoneMsg{what: "approve", pr: ref, ok: fmt.Sprintf("approved %s at %.7s", ref, p.HeadSHA)}
	}
}

func (m Model) handleConfirmKey(k string) (tea.Model, tea.Cmd) {
	name := m.confirmDelete
	m.confirmDelete = ""
	if k != "y" {
		return m, nil
	}
	var views []config.View
	for _, v := range m.views {
		if v.Name != name {
			views = append(views, v)
		}
	}
	if err := m.opts.SaveViews(views); err != nil {
		m.opts.Log.Error("delete view failed", "view", name, "err", err)
		m.flash = "delete: " + err.Error()
		return m, nil
	}
	m.views = views
	m.forgetGoneViews(name)
	if m.active >= len(views) {
		m.active = max(len(views)-1, 0)
	}
	m.cursor, m.detailScroll = 0, 0
	return m, nil
}

func (m Model) viewNamed(name string) (config.View, bool) {
	for _, v := range m.views {
		if v.Name == name {
			return v, true
		}
	}
	return config.View{}, false
}

// forgetGoneViews drops cached results for a view that was renamed or
// deleted, so a later view with the same name starts fresh.
func (m *Model) forgetGoneViews(old string) {
	if old == "" {
		return
	}
	if _, still := m.viewNamed(old); !still {
		delete(m.prs, old)
		delete(m.more, old)
		delete(m.errs, old)
	}
}

// postChoice is a ready review waiting for the user to pick its type; def is
// the type the agent's verdict suggests (taken by enter).
type postChoice struct {
	pr       github.PR
	reviewID int64 // the review shown; a newer one isn't posted in its place
	def      string
	disabled map[string]string // event → why the PR's repo doesn't allow it
}

// approveAnyway is an approve-on-post waiting for y/n because auto-approve's
// rules would hold it for reasons.
type approveAnyway struct {
	pr       github.PR
	reviewID int64
	reasons  []string
}

// blockersMsg carries what would hold an approval of pr.
type blockersMsg struct {
	pr       github.PR
	reviewID int64
	reasons  []string
	err      error
}

var eventLabel = map[string]string{
	github.EventComment:        "comment",
	github.EventRequestChanges: "request changes",
	github.EventApprove:        "approve",
}

// defaultEvent is the review type an agent's verdict suggests.
func defaultEvent(verdict string) string {
	switch verdict {
	case string(agent.Approve):
		return github.EventApprove
	case string(agent.RequestChanges):
		return github.EventRequestChanges
	}
	return github.EventComment
}

func (m Model) handlePostKey(k string) (tea.Model, tea.Cmd) {
	c := *m.confirmPost
	m.confirmPost = nil
	event := map[string]string{"c": github.EventComment, "r": github.EventRequestChanges, "a": github.EventApprove, "enter": c.def}[k]
	switch {
	case event == "" || m.opts.Engine == nil:
		return m, nil // esc, or any other key, cancels
	case c.disabled[event] != "":
		m.flash = c.disabled[event]
		return m, nil
	case event == github.EventApprove:
		e, p, id := m.opts.Engine, c.pr, c.reviewID
		m.flash = fmt.Sprintf("checking %s#%d…", p.Repo, p.Number)
		return m, func() tea.Msg {
			reasons, err := e.ApprovalBlockers(context.Background(), p.Repo, p.Number, id)
			return blockersMsg{pr: p, reviewID: id, reasons: reasons, err: err}
		}
	}
	return m, m.postAs(c.pr, c.reviewID, event)
}

func (m Model) handleApproveAnywayKey(k string) (tea.Model, tea.Cmd) {
	a := *m.approveAnyway
	m.approveAnyway = nil
	if k != "y" || m.opts.Engine == nil {
		return m, nil
	}
	return m, m.postAs(a.pr, a.reviewID, github.EventApprove)
}

// postAs posts p's waiting review as event ("" = the engine's choice).
// reviewID is the review the user chose for (0 = whichever is waiting).
func (m Model) postAs(p github.PR, reviewID int64, event string) tea.Cmd {
	e, ref := m.opts.Engine, fmt.Sprintf("%s#%d", p.Repo, p.Number)
	return func() tea.Msg {
		out, err := e.PostPending(context.Background(), p.Repo, p.Number, reviewID, event)
		if err != nil {
			return engineDoneMsg{what: "post", pr: ref, err: err}
		}
		return engineDoneMsg{what: "post", pr: ref, ok: "posted " + ref + ": " + out}
	}
}

// latestChecks is the startup checks with each one the engine has re-checked
// since (the gh and claude logins) replaced by its latest result.
func latestChecks(startup, latest []preflight.Result) []preflight.Result {
	out := append([]preflight.Result(nil), startup...)
	for _, l := range latest {
		for i := range out {
			if out[i].Name == l.Name {
				out[i] = l
			}
		}
	}
	return out
}
