# Targeted file discussions, persisted help toggle, and file-nav mouse scrolling

## Summary

Three ergonomics improvements to the review workflow and TUI:

1. **Mirrored file and directory discussions** under `changesets/<id>/discussion/` (`discussion/<path>.md`
   for files and `discussion/<dir>/DISCUSSION.md` for directories), reachable from both the CLI
   (`git pair review discussion [path]`, `git pair change discussion [path]`) and the TUI (`D` to create
   or edit in `$EDITOR`, `C` to preview in the right pane or overlay, and a `¶` indicator on files and
   directories with notes, bubbling up onto folded directories).
2. **Toggleable, user-persisted bottom shortcut bar** via `?` across the list, preview pane, overlay, and span
   picker. Hiding it reclaims the footer rows and rule while still surfacing active status messages, drift
   warnings, and the submit prompt, and persists across repositories in `~/.config/git-pair/tui.json`
   (honouring `XDG_CONFIG_HOME`).
3. **Pointer-routed mouse wheel scrolling** for the file navigation column: scrolling over the left column
   (or anywhere when no preview pane is drawn) scrolls only the visible rows of the file tree (or an
   overflowing changeset box) while keeping the cursor and preview fixed in place; the next keyboard
   navigation event snaps the viewport back to the cursor.

## What changed

- **Mirrored file and directory discussions (`internal/changeset`, `internal/cli`, `internal/tui`)**:
  - `Changeset.FileDiscussionPath`, `NormalizeDiscussionTarget`, `ResolveDiscussionTarget`,
    `ResolveFileDiscussionTemplate`, `EnsureFileDiscussion`, and `FileDiscussions` map repository-relative
    files to `changesets/<id>/discussion/<path>.md` and directories to
    `changesets/<id>/discussion/<dir>/DISCUSSION.md` (promoting existing directories without a trailing slash
    and rejecting absolute, escaping, or already-in-`discussion/` paths), with optional repository scaffolding
    via `.git-pair/file-discussion-template.md` (`{{slug}}` and `{{path}}`). Because file discussions always
    append `.md`, a file named `<dir>/DISCUSSION.md` mirrors to `discussion/<dir>/DISCUSSION.md.md` without
    colliding with the directory's own `discussion/<dir>/DISCUSSION.md`.
  - `git pair review discussion [path]` and `git pair change discussion [path]` take an optional file or
    directory path (omitted continues targeting `DISCUSSION.md`); `change discussion <path> --json` includes
    `"target"`. `git pair change combine --discussion` also brings mirrored file and directory discussions
    across into the survivor's `discussion/` tree.
  - In the TUI, `Session.scan` collects mirrored file and directory discussions. The tree marks files and
    open directories with their own notes using cyan `¶` (and folded directories bubble up any nested file or
    subdirectory notes), `D` creates/opens the selected file or directory's discussion in `$EDITOR` (gated on
    live spans), and `C` toggles previewing it in the right pane or overlay (`Enter` in a focused discussion
    preview opens it in `$EDITOR`).
- **Helper bar toggle & user preferences (`internal/tui/prefs.go`, `tui.go`, `picker.go`)**:
  - `PrefsStore` atomically loads and saves `{"show_help": bool}` in `$XDG_CONFIG_HOME/git-pair/tui.json`
    (falling back to `~/.config/git-pair/tui.json`), with graceful fallback and a status note on malformed
    files.
  - `?` toggles `hideHelp`, persists the choice, and reclaims `bandRows()` plus the horizontal rule when
    quiet, while still rendering status notifications, drift banners, and the submit confirmation prompt.
- **File-nav mouse scrolling (`internal/tui/mouse.go`, `tui.go`)**:
  - `handleWheel` routes wheel events by pointer column (`msg.X < m.dividerAt()` or `m.paneWidth() == 0`
    scrolls the left column; `msg.X >= m.dividerAt()` or `modePreview` scrolls the diff). Within the left
    column, scrolling over an overflowing changeset box scrolls the box; otherwise `scrollFiles` shifts only
    `m.scroll` by `wheelStep`, leaving `m.cursor` and the preview pinned until a keyboard navigation event
    snaps the viewport back to the cursor.
- **Docs and gates**: Updated `README.md`, `PRD.md`, `skills/git-pair/SKILL.md`,
  `skills/git-pair/references/cli.md`, and `scripts/gates/pty-walkthrough.sh` (which also pins
  `XDG_CONFIG_HOME` so host preferences never contaminate PTY checks).

## Example

```bash
# Author or reviewer creates/opens a per-file discussion mirroring the source path
$ git pair change discussion src/service.ts
Created changesets/booking-transaction/discussion/src/service.ts.md

$ git pair review discussion src/service.ts   # opens changesets/booking-transaction/discussion/src/service.ts.md
```

In `git pair review`:

- `service.ts ¶` signals an existing per-file discussion; pressing `C` previews it in the right pane (and `C`
  again returns to the diff), while `D` opens it in `$EDITOR`.
- Pressing `?` hides the bottom shortcut bar immediately and saves `{"show_help": false}` to
  `~/.config/git-pair/tui.json`; pressing `?` again restores it.
- Rolling the mouse wheel over the file list scrolls the list viewport without flickering the preview until
  the cursor would scroll out of view; rolling over the right pane continues scrolling the diff.

## What is intentionally not changing

- Changeset-wide `DISCUSSION.md` remains the default when no path is passed to `review discussion` or
  `change discussion`, and keeps its row in the changeset box.
- Survival rules (`internal/survival`) and diff-identity exclusions (`internal/git/diffdigest.go`, `check`)
  already treat everything under `changesets/<id>/` except `ABOUT.md` as non-blocking conversation artifacts,
  so mirrored files under `changesets/<id>/discussion/` inherit those semantics without new exceptions.
- Mouse clicks still change no review state or focus; only the wheel is read, controlled by `git-pair.mouse`.

## Design decisions

- **Mirrored under `discussion/` rather than directly under `changesets/<id>/`**: Placing per-file notes at
  `changesets/<id>/discussion/<path>.md` prevents collisions with `ABOUT.md`, `DISCUSSION.md`, and
  `CHANGESET.yaml` for root-level repository files while keeping all per-file notes grouped in one subtree.
- **User-level config file (`~/.config/git-pair/tui.json`) instead of git config**: Hiding the shortcut bar
  is a personal terminal preference that should follow the reviewer across repositories without touching
  local or global `.gitconfig`. `reviewModel.prefs` stays `nil` in direct unit tests so tests never write to
  a developer's home directory.
- **Viewport-only wheel scrolling with cursor snap-back**: Scrolling the file tree with the mouse wheel
  shifts only `m.scroll` by `wheelStep` (3 rows) and leaves `m.cursor` (and the right-hand preview) pinned in
  place, so a reviewer can preview one file while scrolling the tree to get a lay of the land. The next
  keyboard navigation event runs `clamp()` and snaps the viewport back to the cursor.

## Where to look hardest

- `internal/tui/tui.go` (`bandRows`, `chromeRows`, `overlayChrome`, `maxHiddenBandRows`): Verify that
  on-demand status messages and drift warnings while `hideHelp` is true never overflow small terminal heights
  and still satisfy the fixed-band invariants when `hideHelp` is false.
- `internal/tui/tui.go` (`toggleFileDiscussionPreview`, `syncPreviewSource`, `ensurePreview`): Check focus
  transitions between the file tree, focused preview pane, and narrow-terminal overlay when `C` is toggled.
- `internal/tui/mouse.go` (`handleWheel`, `scrollFiles`, `scrollMeta`): Check column partitioning at
  `m.dividerAt()` and interaction with `ensurePreview()` when the cursor clamps onto a new row.

## Validation

- `mise run format` and `mise run check` (Prettier check, `gofmt`, `go vet`, full sharded Go test suite),
  including new tests in `internal/changeset/discussion_test.go`, `internal/cli/review_test.go`,
  `internal/cli/change_combine_test.go`, `internal/cli/contract_test.go`,
  `internal/tui/prefs_internal_test.go`, `internal/tui/mouse_internal_test.go`, and
  `internal/tui/file_discussion_internal_test.go`.
- `mise run build` followed by all four gate scripts:
  - `bash scripts/gates/e2e-29.sh | cat` (piped because `run_command` allocates a PTY where `</dev/null`
    and PTY stdout are both char devices)
  - `bash scripts/gates/landing-route.sh | cat`
  - `bash scripts/gates/pty-walkthrough.sh` (including new real-PTY scenarios for `?` hide/persist/restore,
    `¶` indicator, and `C` per-file discussion preview)
  - `bash scripts/gates/ci-integrate.sh | cat` (132 checks)
