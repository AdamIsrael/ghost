package preflight

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// fake answers commands keyed by "name arg1 arg2".
func fake(responses map[string]error) Runner {
	return fakeOut(nil, responses)
}

// fakeOut answers commands keyed by "name arg1 arg2" with the given output
// and error. Unlisted commands succeed: a version line, or a logged-in
// Claude for its login check.
func fakeOut(outs map[string]string, errs map[string]error) Runner {
	return func(_ context.Context, name string, args ...string) (string, error) {
		key := strings.Join(append([]string{name}, args...), " ")
		out, ok := outs[key]
		if !ok {
			out = name + " version 1.0"
			if key == "claude auth status --json" {
				out = `{"loggedIn": true, "authMethod": "claude.ai"}`
			}
		}
		return out, errs[key]
	}
}

func find(rs []Result, name string) Result {
	for _, r := range rs {
		if r.Name == name {
			return r
		}
	}
	return Result{}
}

func TestRunAllOK(t *testing.T) {
	rs := Run(context.Background(), fake(nil))
	if len(rs) != 3 || !AllOK(rs) {
		t.Fatalf("want 3 passing results, got %+v", rs)
	}
	if rs[0].Name != "git" || rs[1].Name != "gh" || rs[2].Name != "claude" {
		t.Errorf("order = %s,%s,%s", rs[0].Name, rs[1].Name, rs[2].Name)
	}
	if find(rs, "git").Detail != "git version 1.0" {
		t.Errorf("detail = %q", find(rs, "git").Detail)
	}
}

func TestRunMissingBinary(t *testing.T) {
	rs := Run(context.Background(), fake(map[string]error{"claude --version": exec.ErrNotFound}))
	r := find(rs, "claude")
	if r.OK || !strings.Contains(r.Detail, "not found") || r.Fix == "" {
		t.Fatalf("claude result = %+v", r)
	}
	if AllOK(rs) {
		t.Error("AllOK should be false")
	}
}

func TestRunGhNotAuthenticated(t *testing.T) {
	rs := Run(context.Background(), fake(map[string]error{"gh auth status": errors.New("exit status 1")}))
	r := find(rs, "gh")
	if r.OK || !strings.Contains(r.Fix, "gh auth login") {
		t.Fatalf("gh result = %+v", r)
	}
}

func TestGhAuthFailureShowsGhMessage(t *testing.T) {
	run := func(_ context.Context, name string, args ...string) (string, error) {
		if name == "gh" && len(args) > 0 && args[0] == "auth" {
			return "error connecting to api.github.com\ncheck your internet connection", errors.New("exit status 1")
		}
		return name + " 1.0", nil
	}
	r := find(Run(context.Background(), run), "gh")
	if r.OK || !strings.Contains(r.Detail, "error connecting to api.github.com") {
		t.Fatalf("gh result = %+v", r)
	}
}

func TestLoginsOK(t *testing.T) {
	rs := Logins(context.Background(), fake(nil))
	if len(rs) != 2 || rs[0].Name != "gh" || rs[1].Name != "claude" || !AllOK(rs) {
		t.Fatalf("results = %+v", rs)
	}
}

func TestLoginsClaudeLoggedOut(t *testing.T) {
	rs := Logins(context.Background(), fakeOut(map[string]string{"claude auth status --json": `{"loggedIn": false}`}, nil))
	want := Result{Name: "claude", Detail: "not logged in", Fix: "run claude auth login"}
	if got := find(rs, "claude"); got != want {
		t.Errorf("claude = %+v, want %+v", got, want)
	}
}

func TestLoginsClaudeCommandFails(t *testing.T) {
	rs := Logins(context.Background(), fakeOut(
		map[string]string{"claude auth status --json": "error: unknown command 'auth'"},
		map[string]error{"claude auth status --json": errors.New("exit status 1")}))
	want := Result{Name: "claude", Detail: "error: unknown command 'auth'", Fix: "run claude auth login"}
	if got := find(rs, "claude"); got != want {
		t.Errorf("claude = %+v, want %+v", got, want)
	}
}

func TestLoginsClaudeUnreadable(t *testing.T) {
	rs := Logins(context.Background(), fakeOut(map[string]string{"claude auth status --json": "not json"}, nil))
	if got := find(rs, "claude"); got.OK || got.Detail != "could not read login status" {
		t.Errorf("claude = %+v", got)
	}
}

func TestLoginsGhFails(t *testing.T) {
	rs := Logins(context.Background(), fakeOut(
		map[string]string{"gh auth status": "token expired"},
		map[string]error{"gh auth status": errors.New("exit status 1")}))
	want := Result{Name: "gh", Detail: "token expired", Fix: "run gh auth login"}
	if got := find(rs, "gh"); got != want {
		t.Errorf("gh = %+v, want %+v", got, want)
	}
}

// A login command that hangs must not hold the check forever.
func TestLoginsTimeout(t *testing.T) {
	var unbounded []string
	run := func(ctx context.Context, name string, args ...string) (string, error) {
		if d, ok := ctx.Deadline(); !ok || time.Until(d) > checkTimeout {
			unbounded = append(unbounded, name)
		}
		return fake(nil)(ctx, name, args...)
	}
	Logins(context.Background(), run)
	if len(unbounded) > 0 {
		t.Errorf("commands without a %s deadline: %v", checkTimeout, unbounded)
	}
}

func TestRunClaudeChecksLogin(t *testing.T) {
	rs := Run(context.Background(), fakeOut(map[string]string{"claude auth status --json": `{"loggedIn": false}`}, nil))
	if r := find(rs, "claude"); r.OK || r.Detail != "not logged in" {
		t.Errorf("claude = %+v", r)
	}
}

// The real CLI exits 1 when logged out and prints JSON over several lines.
func TestLoginsClaudeLoggedOutExitsNonZero(t *testing.T) {
	out := "{\n  \"loggedIn\": false,\n  \"authMethod\": \"none\"\n}"
	rs := Logins(context.Background(), fakeOut(
		map[string]string{"claude auth status --json": out},
		map[string]error{"claude auth status --json": errors.New("exit status 1")}))
	want := Result{Name: "claude", Detail: "not logged in", Fix: "run claude auth login"}
	if got := find(rs, "claude"); got != want {
		t.Errorf("claude = %+v, want %+v", got, want)
	}
}

// A notice printed before the JSON (combined output) doesn't hide it.
func TestLoginsClaudeJSONAfterNotice(t *testing.T) {
	out := "Update available: 2.2.0\n{\"loggedIn\": true}"
	if got := find(Logins(context.Background(), fakeOut(map[string]string{"claude auth status --json": out}, nil)), "claude"); !got.OK {
		t.Errorf("claude = %+v, want logged in", got)
	}
}

// gh auth status starts with the host name; the reason is on the line
// marked X.
func TestLoginsGhReasonFromMarkedLine(t *testing.T) {
	out := "github.com\n  X Failed to log in to github.com account octo (default)\n  - Active account: true\n  - The token in default is invalid."
	rs := Logins(context.Background(), fakeOut(
		map[string]string{"gh auth status": out},
		map[string]error{"gh auth status": errors.New("exit status 1")}))
	if got := find(rs, "gh"); got.Detail != "Failed to log in to github.com account octo (default)" {
		t.Errorf("gh detail = %q", got.Detail)
	}
}

func TestLoginsMissingBinary(t *testing.T) {
	notFound := &exec.Error{Name: "x", Err: exec.ErrNotFound}
	rs := Logins(context.Background(), fake(map[string]error{"gh auth status": notFound, "claude auth status --json": notFound}))
	if r := find(rs, "gh"); r.OK || r.Detail != NotFound || r.Fix != "install gh: https://cli.github.com" {
		t.Errorf("gh = %+v", r)
	}
	if r := find(rs, "claude"); r.OK || r.Detail != NotFound || !strings.HasPrefix(r.Fix, "install Claude Code") {
		t.Errorf("claude = %+v", r)
	}
}

func TestRunGhLoginFixPlain(t *testing.T) {
	rs := Run(context.Background(), fake(map[string]error{"gh auth status": errors.New("exit 1")}))
	if r := find(rs, "gh"); r.Fix != "run gh auth login" {
		t.Errorf("fix = %q", r.Fix)
	}
}
