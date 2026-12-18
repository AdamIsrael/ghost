package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestActionRulesMatch(t *testing.T) {
	rules := ActionRules{"org:MyOrg", "repo:other/API"}
	for repo, want := range map[string]string{
		"myorg/api": "org:MyOrg",
		"MYORG/x":   "org:MyOrg",
		"other/api": "repo:other/API",
		"other/web": "",
	} {
		if got := rules.Match(repo); got != want {
			t.Errorf("Match(%q) = %q, want %q", repo, got, want)
		}
	}
	if got := (ActionRules{"org:my"}).Match("myorg/api"); got != "" {
		t.Errorf("org:my matched myorg/api: %q", got)
	}
	if got := ActionRules(nil).Match("a/b"); got != "" {
		t.Errorf("nil rules matched: %q", got)
	}
}

func TestActionRulesInvalid(t *testing.T) {
	rules := ActionRules{"org:a", "repo:a/b", "a/b", "org:", "repo:a", "repo:a/b/c", "team:x", "repo:/b"}
	want := []string{"a/b", "org:", "repo:a", "repo:a/b/c", "team:x", "repo:/b"}
	if got := rules.invalid(); !reflect.DeepEqual(got, want) {
		t.Errorf("invalid = %q, want %q", got, want)
	}
}

func TestValidateRejectsBadActionRules(t *testing.T) {
	cfg := mustParse(t, "disable_approve = [\"myorg\"]\n"+minimal)
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), `disable_approve: "myorg" must be "org:NAME" or "repo:OWNER/NAME"`) {
		t.Errorf("err = %v", err)
	}
	cfg = mustParse(t, "disable_request_changes = [\"org:ok\", \"repo:x\"]\n"+minimal)
	err = cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), `disable_request_changes: "repo:x"`) || strings.Contains(err.Error(), `"org:ok"`) {
		t.Errorf("err = %v", err)
	}
	cfg = mustParse(t, "disable_approve = [\"org:a\"]\ndisable_request_changes = [\"repo:a/b\"]\n"+minimal)
	if err := cfg.Validate(); err != nil {
		t.Errorf("valid rules rejected: %v", err)
	}
	if cfg.DisableApprove.Match("a/x") != "org:a" || cfg.DisableRequestChanges.Match("A/B") != "repo:a/b" {
		t.Errorf("parsed rules = %q / %q", cfg.DisableApprove, cfg.DisableRequestChanges)
	}
}
