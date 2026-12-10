package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"gitpair/internal/span"
)

func TestPrefsStoreLoadSaveAndDefaults(t *testing.T) {
	dir := t.TempDir()
	store := NewPrefsStore(filepath.Join(dir, "git-pair", "tui.json"))

	// Missing file returns default (help visible) with no note.
	got := store.Load()
	if got.Prefs.HideHelp || got.Note != "" {
		t.Fatalf("missing prefs = %+v, want HideHelp=false and empty note", got)
	}

	// Saving HideHelp=true persists across reloads.
	if err := store.Save(Prefs{HideHelp: true}); err != nil {
		t.Fatalf("Save(true): %v", err)
	}
	got = store.Load()
	if !got.Prefs.HideHelp || got.Note != "" {
		t.Errorf("reloaded prefs = %+v, want HideHelp=true", got)
	}

	// Saving HideHelp=false restores the default.
	if err := store.Save(Prefs{HideHelp: false}); err != nil {
		t.Fatalf("Save(false): %v", err)
	}
	got = store.Load()
	if got.Prefs.HideHelp || got.Note != "" {
		t.Errorf("reloaded prefs = %+v, want HideHelp=false", got)
	}

	// Malformed JSON falls back to default with a note rather than failing.
	if err := os.WriteFile(store.Path(), []byte("{not json"), 0o644); err != nil {
		t.Fatalf("write corrupt prefs: %v", err)
	}
	got = store.Load()
	if got.Prefs.HideHelp || got.Note == "" {
		t.Errorf("corrupt prefs = %+v, want HideHelp=false and a note", got)
	}
}

func TestDefaultPrefsStoreHonoursXDGConfigHome(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	store := DefaultPrefsStore()
	want := filepath.Join(dir, "git-pair", "tui.json")
	if store.Path() != want {
		t.Errorf("DefaultPrefsStore().Path() = %q, want %q", store.Path(), want)
	}
}

func TestQuestionMarkTogglesHelpReclaimsRowsAndPersists(t *testing.T) {
	store := NewPrefsStore(filepath.Join(t.TempDir(), "tui.json"))
	m := navModel(t)
	m.prefs = store
	m.width, m.height = 100, 24

	beforeArea := m.rowArea()
	beforeBand := m.bandRows()
	if beforeBand == 0 {
		t.Fatal("fixture starts with no shortcut bar")
	}
	if !strings.Contains(ansi.Strip(m.View()), "q quit") {
		t.Fatal("shortcut bar not visible before toggle")
	}

	// Press `?` to hide the helper text.
	m = pressRune(m, '?')
	if !m.hideHelp {
		t.Fatal("`?` did not hide the helper bar")
	}
	if m.bandRows() != 0 {
		t.Errorf("bandRows() = %d when quiet and hidden, want 0", m.bandRows())
	}
	if m.rowArea() <= beforeArea {
		t.Errorf("hiding the helper bar did not reclaim rows: before=%d, after=%d", beforeArea, m.rowArea())
	}
	if strings.Contains(ansi.Strip(m.View()), "q quit") {
		t.Errorf("shortcut bar still drawn after `?`:\n%s", ansi.Strip(m.View()))
	}
	assertFrameFits(t, m)

	// Persisted to the user-level file.
	if loaded := store.Load(); !loaded.Prefs.HideHelp {
		t.Errorf("persisted prefs = %+v, want HideHelp=true", loaded.Prefs)
	}

	// Status messages, drift warnings, and the submit prompt still appear when needed.
	m.setStatus("cannot mark ABOUT.md", false)
	if m.bandRows() == 0 {
		t.Error("status message got 0 band rows while help is hidden")
	}
	if !strings.Contains(ansi.Strip(m.View()), "cannot mark ABOUT.md") {
		t.Errorf("status message hidden while help is hidden:\n%s", ansi.Strip(m.View()))
	}
	assertFrameFits(t, m)
	m.setStatus("", false)

	m.sess.setDrift([]span.Drift{{Name: "refs/heads/probe", Pinned: "abc1234", Current: "def5678"}})
	if m.bandRows() == 0 || !strings.Contains(ansi.Strip(m.View()), "[r] refresh") {
		t.Errorf("drift warning hidden while help is hidden:\n%s", ansi.Strip(m.View()))
	}
	assertFrameFits(t, m)
	m.sess.setDrift(nil)

	m.mode = modeSubmit
	if m.bandRows() == 0 || !strings.Contains(ansi.Strip(m.View()), "Submit review:") {
		t.Errorf("submit prompt hidden while help is hidden:\n%s", ansi.Strip(m.View()))
	}
	assertFrameFits(t, m)
	m.mode = modeFiles

	// Press `?` again to show the helper bar and persist the restoration.
	m = pressRune(m, '?')
	if m.hideHelp {
		t.Fatal("second `?` did not restore the helper bar")
	}
	if m.rowArea() != beforeArea {
		t.Errorf("restoring helper bar gave rowArea %d, want %d", m.rowArea(), beforeArea)
	}
	if !strings.Contains(ansi.Strip(m.View()), "q quit") {
		t.Errorf("shortcut bar did not return after second `?`:\n%s", ansi.Strip(m.View()))
	}
	if loaded := store.Load(); loaded.Prefs.HideHelp {
		t.Errorf("persisted prefs after restore = %+v, want HideHelp=false", loaded.Prefs)
	}
}

func TestQuestionMarkWorksInPreviewAndOverlay(t *testing.T) {
	m := focusPane(t, focusFixture(t, 40))
	beforeBody := m.previewBodyRows()

	m = paneKey(t, m, runeKey('?'))
	if !m.hideHelp {
		t.Fatal("`?` in focused preview pane did not hide help")
	}
	if m.previewBodyRows() <= beforeBody {
		t.Errorf("preview body did not grow when help was hidden: before=%d after=%d", beforeBody, m.previewBodyRows())
	}
	assertFrameFits(t, m)

	// And in the full-screen overlay.
	ov := openOverlay(t, overlayModel(t, 40))
	ovBefore := ov.previewBodyRows()
	ov = pressKey(t, ov, runeKey('?'))
	if !ov.hideHelp || ov.previewBodyRows() <= ovBefore {
		t.Errorf("`?` in overlay: hideHelp=%v, body %d->%d", ov.hideHelp, ovBefore, ov.previewBodyRows())
	}
	assertFrameFits(t, ov)

	// While typing in the search field, `?` is a literal search character, not a toggle.
	ov = pressKey(t, ov, runeKey('/'))
	ov = pressKey(t, ov, runeKey('?'))
	if !ov.hideHelp || ov.searchInput != "?" {
		t.Errorf("`?` in search input: hideHelp=%v, searchInput=%q", ov.hideHelp, ov.searchInput)
	}
	_ = tea.KeyEsc
}
