# Configurable review actions (issue #49)

## Intent

An organization asked that Ghost not request changes on its PRs. More
generally, Approve and Request Changes must be switchable off for specific
orgs and repos, while Comment stays available everywhere.

## Config

Two top-level keys in `config.toml`, both empty by default:

```toml
disable_request_changes = ["org:myorg", "repo:otherorg/api"]
disable_approve         = ["repo:myorg/infra"]
```

- `org:NAME` matches every repo whose owner (org or user) is NAME.
- `repo:OWNER/NAME` matches that one repo.
- Matching ignores case.
- Any other entry (no prefix, unknown prefix, empty name, `repo:` without
  exactly one `/`) is a startup config error naming the key and the entry.

## Behavior (enforced in the engine; the TUI only mirrors it)

- **Request Changes disabled for the PR's repo**
  - A review whose verdict is `request_changes` posts as COMMENT. This covers
    both the agent's verdict and one Ghost forced because a blocking thread is
    still open. It applies to `P` with Enter and to `post_mode = "auto"`.
  - The verdict note ("Changes requested because…") is appended to the body,
    as it is for a request-changes post, so the reason isn't lost.
  - The outcome line adds `; posted as a comment: requesting changes is
    disabled for <rule> (disable_request_changes)`.
  - An explicit request to post as REQUEST_CHANGES is refused with that reason.
- **Approve disabled for the PR's repo**
  - Auto-approve marks the review "no" with the reason
    `approving is disabled for <rule> (disable_approve)`.
  - `Approve`, `ApproveByHand` and posting as APPROVE are refused with the
    same reason.
- **TUI**
  - The `P` prompt lists only the allowed actions. If the verdict's default is
    disabled, Enter means comment.
  - A disabled key in the `P` prompt shows the reason and closes the prompt.
  - `a` shows the reason instead of a confirm prompt when approval is disabled.
- **Retries:** a retry of a post whose result is unknown keeps its first event.
  That attempt may already be on GitHub, and it was gated when it was made.

## Approaches considered

1. Per-view settings: dropped. A PR can be in several views with conflicting
   settings, and auto-post/auto-approve have no current view.
2. One global on/off per action: dropped as too coarse for an org-specific
   request.
3. **Chosen (user's design):** global lists of `org:`/`repo:` rules.

## Non-goals

Disabling Comment, wildcards, team rules, and editing the lists from the TUI.
