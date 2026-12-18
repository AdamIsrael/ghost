package config

import "strings"

// ActionRules lists the orgs and repos a review action is disabled for:
// "org:NAME" matches every repo NAME owns, "repo:OWNER/NAME" one repo.
// Matching ignores case, as GitHub does.
type ActionRules []string

// Match returns the first rule that covers repo ("owner/name"), as written
// in the config, or "" when none does.
func (a ActionRules) Match(repo string) string {
	owner, _, _ := strings.Cut(repo, "/")
	for _, rule := range a {
		kind, name, _ := strings.Cut(rule, ":")
		switch kind {
		case "org":
			if strings.EqualFold(name, owner) {
				return rule
			}
		case "repo":
			if strings.EqualFold(name, repo) {
				return rule
			}
		}
	}
	return ""
}

// invalid returns the entries that are not "org:NAME" or "repo:OWNER/NAME".
func (a ActionRules) invalid() []string {
	var bad []string
	for _, rule := range a {
		kind, name, _ := strings.Cut(rule, ":")
		ok := false
		switch kind {
		case "org":
			ok = name != "" && !strings.Contains(name, "/")
		case "repo":
			owner, repo, found := strings.Cut(name, "/")
			ok = found && owner != "" && repo != "" && !strings.Contains(repo, "/")
		}
		if !ok {
			bad = append(bad, rule)
		}
	}
	return bad
}
