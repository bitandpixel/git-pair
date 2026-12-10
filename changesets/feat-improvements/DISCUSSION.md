# Discussion

## Mirroring discussions for directories

### Response

Yes — package- and directory-level feedback is a great fit, and it maps cleanly without colliding with file
discussions:

- File `internal/tui/mouse.go` → `changesets/<id>/discussion/internal/tui/mouse.go.md`
- Directory `internal/tui/` → `changesets/<id>/discussion/internal/tui/DISCUSSION.md`
- File `internal/tui/DISCUSSION.md` → `changesets/<id>/discussion/internal/tui/DISCUSSION.md.md` (still
  distinct because file targets always append `.md`)

Both `git pair review discussion <dir>` and `git pair change discussion <dir>` now accept directory paths
(with or without a trailing slash when the directory exists in the working tree), `change combine --discussion`
brings directory discussions across too, and in the TUI directory rows now support `D` (edit/create), `C`
(preview in the right pane or overlay), and `¶` (shown on an open directory when it has its own
`DISCUSSION.md`, and bubbled up on a folded directory for any nested file or subdirectory discussion).

## Keeping the cursor in place on file-nav mouse wheel scroll

### Response

Updated `scrollFiles` and `scrollMeta` so wheel scrolling over the left column moves only the visible rows
(`m.scroll` / `m.metaScroll`) and leaves the cursor and right-hand preview pinned in place. Any keyboard
navigation event runs `clamp()` and snaps the viewport right back to the cursor, so you can read a file in
the preview pane while scrolling the file tree to scan the rest of the changeset.
