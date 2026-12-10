package tui

import (
	"context"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"gitpair/internal/git"
)

// The wheel, and the one setting that decides whether the terminal reports it to us.
//
// Asking for the wheel costs the terminal its own click-drag selection until the reviewer holds
// Shift, so the choice is a setting rather than a constant. It is worth asking: the session lives
// on the alternate screen, and a terminal inside tmux gives the wheel to whatever is on that
// screen — where a program that never asked for the mouse simply never sees it. So the wheel is
// already lost while the session runs; reporting is the only way to get it back.

// MouseSetting is the session's answer to whether the terminal should report wheel events,
// resolved once before the program starts.
type MouseSetting struct {
	// Report is whether to ask the terminal for button and wheel events.
	Report bool
	// Note is what to tell the reviewer about a value the session could not use. It is empty
	// for a value it read, which is every ordinary run.
	Note string
}

// mouseConfig is the setting that decides it. It is in the tool's own namespace because there is
// no git setting it overrides: git has no opinion about who scrolls a TUI.
const mouseConfig = "git-pair.mouse"

// ResolveMouse reads git-pair.mouse from the repository the session runs in. The wheel is on
// unless the reviewer turned it off, because the setting exists to opt out of a thing the session
// does for you rather than to unlock a thing you have to remember to ask for.
//
// git's own boolean vocabulary is git's, not this package's copy of it: true/yes/on/1 and
// false/no/off/0, in any case. A value outside it keeps the default and says so, because a
// reviewer who typed `diabled` should hear that it did nothing rather than wonder whether the
// wheel was ever meant to work.
func ResolveMouse(ctx context.Context, repo *git.Repo) MouseSetting {
	on := MouseSetting{Report: true}
	if repo == nil {
		return on
	}
	value, err := repo.Git(ctx, "config", "--get", mouseConfig)
	if err != nil {
		// `config --get` exits 1 for a key nobody set, which is the ordinary case. Anything else
		// git has to say is a reason to keep the default, not to refuse a review session over a
		// wheel.
		return on
	}
	value = strings.TrimSpace(value)
	switch strings.ToLower(value) {
	case "", "true", "yes", "on", "1":
		return on
	case "false", "no", "off", "0":
		return MouseSetting{Report: false}
	}
	return MouseSetting{
		Report: true,
		Note: fmt.Sprintf("%s=%q is not a boolean, so the wheel stayed on, which is the default",
			mouseConfig, value),
	}
}

// wheelStep is how many rows one notch of the wheel moves the diff. Three is the distance a notch
// moves a pager, and the reviewer who wants half a page has ctrl-d and ctrl-u, which keep a line
// of context across the break the way a wheel notch does not.
const wheelStep = 3

// handleWheel routes one notch of the mouse wheel by pointer position: over the preview column
// (or anywhere in the full-screen diff overlay) it scrolls the diff; over the left column (or
// anywhere when no preview pane is drawn) it scrolls the changeset box when the pointer is over
// an overflowing box, and otherwise scrolls only the visible rows of the file nav while leaving
// the cursor and preview in place. The next keyboard navigation event snaps the viewport back to
// the cursor, so a reviewer can preview one file while scrolling the list to get a lay of the land.
//
// Nothing else reads the mouse. A click changes no review state, so a reviewer can rest a finger
// on the button without wondering what the screen is about to mark.
func (m reviewModel) handleWheel(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	// The pointer is an interaction with this screen the way a keystroke is, so a count still being
	// typed is spent here rather than left for the next `j` to honour -- a notch the reviewer rolled
	// between the number and the key is the reviewer changing their mind about the distance. What
	// does not spend it is the clock and the terminal: the drift tick, an expiring note, a resize and
	// a patch arriving are nobody's keystroke, and a count typed a row at a time would not survive
	// one of them. The wheel reports motion only under a held button, so a pointer dragged across
	// the window cannot be the thing that clears it either.
	m.count = 0
	if !m.mouse.Report {
		return m, nil
	}
	// One notch is one event on tmux and two on the terminals that report the release as well,
	// so only the press counts: reading both would move six rows where the reviewer rolled one.
	if msg.Action != tea.MouseActionPress {
		return m, nil
	}
	var dir int
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		dir = -1
	case tea.MouseButtonWheelDown:
		dir = 1
	default:
		return m, nil
	}

	switch m.mode {
	case modeSpan:
		return m, nil
	case modePreview:
		return m.scrollPreview(dir, wheelStep)
	case modeFiles, modeSubmit:
		if m.paneWidth() > 0 && msg.X >= m.dividerAt() {
			return m.scrollPreview(dir, wheelStep)
		}
		if msg.Y < m.boxHeight() && len(m.metaRows()) > m.metaWindow() {
			m.scrollMeta(dir, wheelStep)
			return m, nil
		}
		m.scrollFiles(dir, wheelStep)
		return m, nil
	}
	return m, nil
}

// boxHeight is how many terminal rows the changeset box occupies at the top of the left column.
func (m reviewModel) boxHeight() int {
	h := 3 + len(m.visibleMeta())
	if m.parentLine() != "" {
		h++
	}
	return h
}

// scrollFiles shifts only the file tree viewport by step rows in direction dir, leaving m.cursor
// where it is so the preview stays pinned while the reviewer scans the rest of the tree. Any
// subsequent keyboard navigation event runs clamp() and snaps the viewport back to m.cursor.
func (m *reviewModel) scrollFiles(dir, step int) {
	total := m.metaStart
	win := m.filesWindow()
	if total <= win || win <= 0 {
		return
	}
	if step < 1 {
		step = 1
	}
	next := m.scroll + dir*step
	if maxScroll := total - win; next > maxScroll {
		next = maxScroll
	}
	if next < 0 {
		next = 0
	}
	m.scroll = next
}

// scrollMeta shifts only the changeset box viewport by step rows in direction dir, leaving
// m.metaCursor in place the same way scrollFiles leaves m.cursor in place.
func (m *reviewModel) scrollMeta(dir, step int) {
	start, end := m.metaStart, len(m.rows)
	win := m.metaWindow()
	if end-start <= win || win <= 0 {
		return
	}
	if step < 1 {
		step = 1
	}
	next := m.metaScroll + dir*step
	if maxScroll := end - win; next > maxScroll {
		next = maxScroll
	}
	if next < start {
		next = start
	}
	m.metaScroll = next
}

// enableWheel asks bubbletea to start reporting the wheel again. A handoff is why this exists:
// tea.ExecProcess releases the terminal for the child, and bubbletea's RestoreTerminal puts
// bracketed paste and focus reporting back but leaves mouse reporting off. Without this, the
// first trip into vim or the difftool would take the wheel away for the rest of the session.
func enableWheel() tea.Msg {
	return tea.EnableMouseCellMotion()
}

// wheelBack returns the command a handoff owes for the wheel, folded into whatever the caller was
// already returning. A session that never asked for the mouse owes nothing back, so it returns the
// caller's command untouched.
func (m reviewModel) wheelBack(cmd tea.Cmd) tea.Cmd {
	if !m.mouse.Report {
		return cmd
	}
	if cmd == nil {
		return enableWheel
	}
	return tea.Batch(cmd, enableWheel)
}
