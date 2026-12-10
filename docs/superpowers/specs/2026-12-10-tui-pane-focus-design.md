# TUI pane focus and detail scrolling (issue #46)

## Intent

Long reviews and PR descriptions don't fit in the details pane. Today
`renderDetail` truncates the description with "… N more lines (o opens the
PR)", and long review/thread sections push the description off-screen
entirely. The user wants to move focus to the details pane and scroll it.

## Keys

| Key | List focused | Details focused |
|---|---|---|
| `tab` / `shift+tab` | next / previous view | next / previous view (focus stays) |
| `→` / `l` | focus details | — |
| `←` / `h` | — | focus list |
| `↑↓` / `jk` | move PR cursor | scroll 1 line |
| `PgUp` / `PgDn` | move cursor one page | scroll one page |

`←/→/h/l` no longer switch views; only `tab`/`shift+tab` do (user decision).
`h/l` mirror the arrows (our call, keeps vim keys consistent).

## Behavior

- The whole details pane scrolls (header, review, threads, description).
- Scroll clamps at top and bottom.
- Scroll resets to the top when the selected PR changes or the view changes.
- The focused pane is visibly marked (highlighted divider/heading).
- The "… N more lines" truncation becomes a scroll indicator (e.g. "↓ 12 more").
- On narrow terminals (no details pane, `detailW < minDetailWidth`), `→` is
  a no-op and focus stays on the list.

## Approaches considered

1. `tab` switches panes, views move to arrows — rejected: user wants tab for views.
2. `enter` focuses details — rejected: user chose arrows.
3. **Chosen:** tab/shift+tab for views only; left/right arrows switch panes;
   up/down/PgUp/PgDn act on the focused pane.

## Non-goals

- Mouse-wheel scrolling (possible follow-up; costs native text selection).
- Independent list-pane scrolling beyond what cursor movement already does.

## Where it lands

- `Model`: a focus field and a detail scroll offset.
- `handleKey` (`internal/tui/model.go`): key routing per the table.
- `renderDetail` (`internal/tui/render.go`): render a window of lines from the
  offset instead of truncating; scroll indicator.
- Help text / README key docs updated for the changed bindings.
- Tests in `internal/tui/model_test.go` and `views_test.go`.

## Left to the builder

Exact focus styling, scroll-indicator wording, and how PgUp/PgDn page size is
computed (body height minus chrome).
