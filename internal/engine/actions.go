package engine

import (
	"fmt"

	"github.com/AdamIsrael/ghost/internal/github"
)

// DisabledAction says why event (a github.Event* constant) may not be used on
// repo's PRs under disable_approve / disable_request_changes, or "" when it
// may. Comment is always allowed.
func (e *Engine) DisabledAction(repo, event string) string {
	switch event {
	case github.EventApprove:
		if rule := e.cfg.DisableApprove.Match(repo); rule != "" {
			return fmt.Sprintf("approving is disabled for %s (disable_approve)", rule)
		}
	case github.EventRequestChanges:
		if rule := e.cfg.DisableRequestChanges.Match(repo); rule != "" {
			return fmt.Sprintf("requesting changes is disabled for %s (disable_request_changes)", rule)
		}
	}
	return ""
}
