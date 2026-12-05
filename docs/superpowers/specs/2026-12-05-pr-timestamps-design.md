# PR timestamps in the detail panel (issue #37)

## Intent

When viewing a PR for review, show when it was opened and last updated, so
the reviewer knows how current it is and how long it has been in review.

## Goals

- Show the PR's created and last-updated times in the detail panel header.
- Readable at a glance (relative), with the exact day for the opened date.

## Non-goals

- "Ready for review" date for PRs that began as drafts (needs a timeline
  query; can follow later).
- Timestamps in the list rows.

## Approaches

1. **Relative + short date on one header line (picked).** `Opened 12d ago
   (Nov 23)   Updated 3h ago`. Answers "how long waiting" instantly; date
   gives precision. Costs one line of panel height.
2. Absolute timestamps only (`2026-11-23 14:02`). Precise, but the reader
   has to do the arithmetic, which is the question the issue asks.
3. Fold into the existing `by @author` line. Saves a line but makes that
   line long enough to truncate on narrow terminals.

## Design

- `internal/github`: add `createdAt` to both GraphQL queries (search and
  single-PR), `prNode.CreatedAt`, and `PR.CreatedAt`; update testdata
  fixtures.
- `internal/tui/render.go`: new line directly under the `by @author +N −N`
  line: `Opened <ago> (<Mon D>)   Updated <ago>`. Muted style. A zero
  timestamp omits its half; both zero omits the line.
- New helper `ago(t, now time.Time) string`: `just now` (<1m), `5m ago`, `3h ago`,
  `12d ago`, `4mo ago`, `1y ago`. `now` is passed in for testability.
- Note: GitHub's `updatedAt` moves on any activity (comments, labels,
  commits), not only code changes.

## Left to the builder

- How `now` reaches `renderDetail` (parameter vs. field), following
  existing patterns.
- Short-date format includes the year when it differs from the current one.
