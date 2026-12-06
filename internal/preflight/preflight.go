// Package preflight verifies the external tools Ghost shells out to.
package preflight

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"time"
)

// Runner executes a command and returns its trimmed combined output.
type Runner func(ctx context.Context, name string, args ...string) (string, error)

func ExecRunner(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

type Result struct {
	Name   string
	OK     bool
	Detail string
	Fix    string
}

const checkTimeout = 10 * time.Second

// NotFound is a Result's Detail when the tool isn't installed.
const NotFound = "not found on PATH"

const (
	ghInstall     = "install gh: https://cli.github.com"
	claudeInstall = "install Claude Code: https://docs.claude.com/en/docs/claude-code"
)

// Run checks git, gh (installed and authenticated) and claude (installed
// and logged in).
func Run(ctx context.Context, run Runner) []Result {
	return []Result{
		version(ctx, run, "git", "install git: https://git-scm.com/downloads"),
		gh(ctx, run),
		claude(ctx, run),
	}
}

// Logins checks only the gh and claude logins, which can expire while Ghost
// runs. Fixes name the login command to run.
func Logins(ctx context.Context, run Runner) []Result {
	return []Result{ghLogin(ctx, run), claudeLogin(ctx, run)}
}

func AllOK(rs []Result) bool {
	for _, r := range rs {
		if !r.OK {
			return false
		}
	}
	return true
}

func version(ctx context.Context, run Runner, name, fix string) Result {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	out, err := run(ctx, name, "--version")
	if err != nil {
		detail := err.Error()
		if errors.Is(err, exec.ErrNotFound) {
			detail = NotFound
		}
		return Result{Name: name, Detail: detail, Fix: fix}
	}
	return Result{Name: name, OK: true, Detail: firstLine(out)}
}

func gh(ctx context.Context, run Runner) Result {
	r := version(ctx, run, "gh", ghInstall)
	if !r.OK {
		return r
	}
	if l := ghLogin(ctx, run); !l.OK {
		return l
	}
	return r
}

// ghLogin runs gh auth status. On failure Detail is gh's own reason, or
// NotFound when gh isn't installed.
func ghLogin(ctx context.Context, run Runner) Result {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	if out, err := run(ctx, "gh", "auth", "status"); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return Result{Name: "gh", Detail: NotFound, Fix: ghInstall}
		}
		return Result{Name: "gh", Detail: ghReason(out), Fix: "run gh auth login"}
	}
	return Result{Name: "gh", OK: true, Detail: "logged in"}
}

func claude(ctx context.Context, run Runner) Result {
	r := version(ctx, run, "claude", claudeInstall)
	if !r.OK {
		return r
	}
	if l := claudeLogin(ctx, run); !l.OK {
		return l
	}
	return r
}

// claudeLogin runs claude auth status --json and reads loggedIn. A failing
// command reports Claude's own first line, so an older CLI without the
// command says why.
func claudeLogin(ctx context.Context, run Runner) Result {
	const fix = "run claude auth login"
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	out, err := run(ctx, "claude", "auth", "status", "--json")
	if errors.Is(err, exec.ErrNotFound) {
		return Result{Name: "claude", Detail: NotFound, Fix: claudeInstall}
	}
	// The CLI prints its status as JSON whether or not it exits 0 (logged
	// out exits 1), so read that first. Output is combined, so skip anything
	// printed before the object.
	var st struct {
		LoggedIn *bool `json:"loggedIn"`
	}
	if i := strings.Index(out, "{"); i < 0 || json.Unmarshal([]byte(out[i:]), &st) != nil || st.LoggedIn == nil {
		if err != nil {
			// No status at all: an older CLI, a crash. Show its own words.
			detail := "not logged in"
			if line := strings.TrimSpace(firstLine(out)); line != "" {
				detail = line
			}
			return Result{Name: "claude", Detail: detail, Fix: fix}
		}
		return Result{Name: "claude", Detail: "could not read login status", Fix: fix}
	}
	if !*st.LoggedIn {
		return Result{Name: "claude", Detail: "not logged in", Fix: fix}
	}
	return Result{Name: "claude", OK: true, Detail: "logged in"}
}

// ghReason picks gh auth status's reason for a failure: the line it marks
// with X (the first line is usually just the host name), else the first
// line, else a generic one.
func ghReason(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if t := strings.TrimSpace(l); strings.HasPrefix(t, "X ") {
			return strings.TrimSpace(strings.TrimPrefix(t, "X "))
		}
	}
	if line := strings.TrimSpace(firstLine(out)); line != "" {
		return line // gh's own reason: logged out, network, expired token…
	}
	return "not authenticated"
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
