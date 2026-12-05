// Package policy decides whether a reviewed PR may be approved automatically.
package policy

import (
	"fmt"
	"strings"

	"github.com/AdamIsrael/ghost/internal/agent"
	"github.com/AdamIsrael/ghost/internal/config"
	"github.com/AdamIsrael/ghost/internal/github"
)

type Input struct {
	PR       github.PR
	Verdict  string
	Comments []agent.InlineComment
	// Ratings maps an open thread ID to the severity the agent gave it
	// ("blocking" or "nit"). Nil is valid: every thread not marked OwnNit counts.
	Ratings map[string]string
}

type Decision struct {
	Eligible bool
	// Waiting: not eligible now, but only for reasons that can change on this
	// commit (CI, draft, a human's requested changes), so re-check later.
	Waiting bool
	Reasons []string
}

func (d Decision) Summary() string { return strings.Join(d.Reasons, "; ") }

// Evaluate applies the [auto_approve] rules. CI counts as green when GitHub
// reports SUCCESS, or when there are no checks and no_checks_is_green is set.
func Evaluate(c config.AutoApprove, in Input) Decision {
	var final, transient []string
	if !c.Enabled {
		final = append(final, "auto-approve is disabled")
	}
	switch in.PR.State {
	case "OPEN":
	case "":
		final = append(final, "PR state is unknown") // fail closed
	default:
		final = append(final, "PR is "+strings.ToLower(in.PR.State))
	}
	if in.Verdict != string(agent.Approve) {
		final = append(final, fmt.Sprintf("agent verdict is %s", in.Verdict))
	}
	if c.NoBlockingComments {
		n := 0
		for _, cm := range in.Comments {
			if cm.Severity == "blocking" {
				n++
			}
		}
		if n > 0 {
			final = append(final, fmt.Sprintf("%d blocking comments", n))
		}
	}
	if lines := in.PR.Additions + in.PR.Deletions; c.MaxChangedLines > 0 && lines > c.MaxChangedLines {
		final = append(final, fmt.Sprintf("%d changed lines is over the limit %d", lines, c.MaxChangedLines))
	}
	if in.PR.IsDraft {
		transient = append(transient, "PR is a draft")
	}
	green := in.PR.CIState == "SUCCESS" || (in.PR.CIState == "" && c.NoChecksIsGreen)
	if c.RequireCIGreen && !green {
		state := strings.ToLower(in.PR.CIState)
		if state == "" {
			state = "missing (no checks)"
		}
		transient = append(transient, "CI is "+state)
	}
	if c.NoChangesRequested && in.PR.ReviewDecision == "CHANGES_REQUESTED" {
		transient = append(transient, "a reviewer requested changes")
	}
	if c.NoBlockingComments {
		n := 0
		for _, t := range in.PR.OpenThreads {
			// An explicit rating wins; OwnNit only stands in for a missing one.
			switch r, rated := in.Ratings[t.ID]; {
			case rated:
				if r != "nit" { // unknown ratings fail closed
					n++
				}
			case !t.OwnNit:
				n++
			}
		}
		if n > 0 {
			transient = append(transient, fmt.Sprintf("%d unresolved blocking threads", n))
		}
		if in.PR.ThreadsTruncated {
			transient = append(transient, "too many review threads to check")
		}
	}
	reasons := append(final, transient...)
	return Decision{Eligible: len(reasons) == 0, Waiting: len(final) == 0 && len(transient) > 0, Reasons: reasons}
}
