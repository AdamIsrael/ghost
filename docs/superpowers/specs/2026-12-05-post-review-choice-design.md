# Choose comment, request changes or approve when posting (issue #36)

## Intent

A held review is posted with `P`. Ghost picks the review type itself: `REQUEST_CHANGES` when the agent's verdict is `request_changes`, otherwise `COMMENT`. An agent's "approve" goes up as a comment. Approving is a separate step (auto-approve, or `a`), and each approval is a second review on GitHub. The approval from `a` has no body, and the one from auto-approve has only `approval_message`.

The user reads Ghost's review, agrees with it, and wants to approve on the spot: one action that posts the review as an approval, with Ghost's body and inline comments in it.

## Goals

- `P` offers three choices: comment, request changes, approve. The one matching the agent's verdict is highlighted as the default.
- The review is posted **once**, as the chosen type, with Ghost's body and inline comments.
- Picking approve is the user's call: it goes ahead even when auto-approve's rules would hold it, after a warning that names those rules.
- After an approve this way, auto-approve never sends a second approval for that review.

## Non-goals

- Changing what the agent decides or how its verdict is stored.
- Changing `a` (approve by hand) or auto-approve for reviews posted as comment or request changes.
- Editing the review text before posting.

## Anti-goals

- Two reviews on GitHub for one post (one comment and one approval).
- A post sent twice after a retry or crash. The existing marker check stays in place.
- Approving without seeing what auto-approve would have held it for.
- The audit trail or panel showing the user's choice as the agent's verdict.

## Approaches

- **A. One review with the chosen type (picked).** The engine's post takes the user's choice and posts the review once with it. An approve also records the review as approved, so auto-approve skips it.
- B. Post as a comment, then approve with the same text. This reuses the approve code, but puts two reviews on the PR, which is what the user wants to avoid.
- C. Overwrite the agent's verdict, then post as usual. Smallest change, but it loses what the agent said and misreports it.

## Design (decided with the user)

1. **Choice at post time.** `P` on a PR with a held review opens a prompt: `c` comment · `r` request changes · `a` approve · `esc` cancel. The key for the agent's verdict is highlighted. `enter` takes the highlighted one.
2. **Approve over the rules, with a warning.** When `a` is picked, the prompt first lists what would hold an auto-approval: the reasons from the same check auto-approve uses (for example `CI pending`, `1 unresolved blocking thread`, `superseded: PR head moved`). If there are any, it asks `approve anyway? y/n`. If there are none, it approves directly.
3. **One review.** The review posts with the chosen event and the full body and inline comments.
4. **Approval bookkeeping.** A review posted as an approval is recorded as approved (approval state `approved`, with an audit entry saying it was approved by you when posting). Auto-approve and its rechecks then leave it alone.
5. **Own PRs.** GitHub refuses approve and request changes on your own PR. The existing fallback posts as a comment. In that case the review is **not** recorded as approved, and the message says so: "posted as a comment: GitHub doesn't allow approving your own pull request".
6. **Verdict note.** The line added by #13 ("Changes requested because N open threads are still unresolved: …") explains why the review asks for changes. It goes in the body only when the review is posted as request changes.

## Constraints

- Keep the existing protections in posting: the marker check that finds an earlier attempt on GitHub, the state claim that stops two posts, the secrets scan, and the thread replies from #13. The approval bookkeeping must also happen on the path where the post is found on GitHub from an earlier attempt.
- Reviews that Ghost posts on its own (when reviews aren't held for confirmation) keep today's behaviour: the type comes from the agent's verdict, and approve becomes comment. Only the user's `P` carries a choice.

## Left to the builder

- How the choice reaches the engine: a parameter on `PostPending`, or a new method.
- How the verdict note is kept apart from the summary so it can be left out (stored separately, or rebuilt at post time from the stored thread ratings).
- The exact prompt layout, following the existing `confirmApprove` prompt.
- Test structure, following the existing engine harness and TUI tests.
