package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestFileDiscussionIndicatorInTreeAndFoldedDir(t *testing.T) {
	m := newFileListModelWith(t, map[string]string{
		"internal/app/service.go": "package app\n",
		"internal/app/other.go":   "package app\n",
	})
	discPath, created, err := m.sess.Changeset().EnsureFileDiscussion(m.sess.Repo(), "internal/app/service.go")
	if err != nil || !created {
		t.Fatalf("EnsureFileDiscussion: path=%q created=%v err=%v", discPath, created, err)
	}
	if err := m.sess.Rescan(context.Background()); err != nil {
		t.Fatalf("Rescan: %v", err)
	}
	m.refresh()

	var serviceRow, otherRow, dirRow row
	for _, r := range m.fileRows() {
		switch r.path {
		case "internal/app/service.go":
			serviceRow = r
		case "internal/app/other.go":
			otherRow = r
		case "internal/app/":
			dirRow = r
		}
	}
	if !serviceRow.hasDiscussion {
		t.Error("service.go row missing hasDiscussion=true")
	}
	if otherRow.hasDiscussion {
		t.Error("other.go row unexpectedly marked hasDiscussion=true")
	}
	// Open directory lets its children wear the marker rather than repeating it.
	if dirRow.hasDiscussion {
		t.Error("open internal/app/ directory unexpectedly wears hasDiscussion")
	}
	if !strings.Contains(ansi.Strip(m.rowText(serviceRow)), "\u00b6") {
		t.Errorf("service.go row text %q does not show the discussion indicator", ansi.Strip(m.rowText(serviceRow)))
	}
	if strings.Contains(ansi.Strip(m.rowText(otherRow)), "\u00b6") {
		t.Errorf("other.go row text %q unexpectedly shows the discussion indicator", ansi.Strip(m.rowText(otherRow)))
	}

	// Folding internal/app/ bubbles the indicator up onto the directory row.
	m.setFolded("internal/app/", true)
	for _, r := range m.fileRows() {
		if r.path == "internal/app/" {
			if !r.hasDiscussion || !strings.Contains(ansi.Strip(m.rowText(r)), "\u00b6") {
				t.Errorf("folded directory row %q did not bubble up discussion indicator", ansi.Strip(m.rowText(r)))
			}
			return
		}
	}
	t.Fatal("folded internal/app/ row not found")
}

func TestDCreatesAndOpensMirroredFileDiscussion(t *testing.T) {
	m := previewModel(t)
	idx := indexOfNameBySuffix(t, m, ".go")
	m = focusOnRow(t, m, idx)
	target := m.rows[idx].path
	wantPath, err := m.sess.FileDiscussionPath(target)
	if err != nil {
		t.Fatalf("FileDiscussionPath(%q): %v", target, err)
	}

	updated, cmd := m.Update(runeKey('D'))
	rm := updated.(reviewModel)
	if cmd == nil {
		t.Fatalf("D on %q opened nothing; status=%q", target, rm.status)
	}
	if rm.pendingNote != "Created "+wantPath {
		t.Errorf("pendingNote = %q, want %q", rm.pendingNote, "Created "+wantPath)
	}
	abs := filepath.Join(rm.sess.Repo().Dir, wantPath)
	data, err := os.ReadFile(abs)
	if err != nil {
		t.Fatalf("mirrored discussion file was not written at %s: %v", wantPath, err)
	}
	if got, want := string(data), "# Discussion: "+target+"\n"; got != want {
		t.Errorf("scaffold = %q, want %q", got, want)
	}

	// Refuses on a directory row.
	mDir := focusOnRow(t, m, 0)
	if mDir.rows[0].kind == rowDir {
		got := pressRune(mDir, 'D')
		if !strings.Contains(got.status, "is a directory") {
			t.Errorf("D on directory gave status %q, want directory refusal", got.status)
		}
	}

	// Refuses on a historical span.
	hist, _ := readonlyModel(t, historySel())
	hist = focusOnRow(t, hist, indexOfNameBySuffix(t, hist, ".go"))
	gotHist := pressRune(hist, 'D')
	if !strings.Contains(gotHist.status, "read-only") {
		t.Errorf("D on historical span gave status %q, want read-only refusal", gotHist.status)
	}
}

func TestCTogglesFileDiscussionPreviewInPaneAndOverlay(t *testing.T) {
	m := previewModel(t)
	idx := indexOfNameBySuffix(t, m, ".go")
	m = focusOnRow(t, m, idx)
	m = askPreview(t, m)
	target := m.rows[idx].path
	discPath, err := m.sess.FileDiscussionPath(target)
	if err != nil {
		t.Fatalf("FileDiscussionPath: %v", err)
	}

	// When no discussion file exists yet, `C` previews the empty notice naming `D`.
	m = paneKey(t, m, runeKey('C'))
	if !m.previewDiscussion || m.previewKind != previewDocument || m.previewPath != discPath {
		t.Fatalf("after C: discussion=%v kind=%v path=%q, want doc at %q",
			m.previewDiscussion, m.previewKind, m.previewPath, discPath)
	}
	if view := docView(m); !strings.Contains(view, "does not exist yet") || !strings.Contains(view, "D creates it") {
		t.Errorf("missing file discussion pane = %q, want absence notice naming D", view)
	}

	// Write a discussion file, reload cache, and verify the pane renders its prose.
	if _, _, err := m.sess.Changeset().EnsureFileDiscussion(m.sess.Repo(), target); err != nil {
		t.Fatalf("EnsureFileDiscussion: %v", err)
	}
	if err := os.WriteFile(filepath.Join(m.sess.Repo().Dir, discPath),
		[]byte("# Discussion: "+target+"\n\n## Locking\n\nNeeds a transaction.\n"), 0o644); err != nil {
		t.Fatalf("write discussion: %v", err)
	}
	m.docs = nil
	m = askPreview(t, m)
	if view := docView(m); !strings.Contains(view, "Needs a transaction.") {
		t.Errorf("file discussion preview did not show prose:\n%s", view)
	}

	// Focusing the pane and pressing Enter opens the discussion in $EDITOR; `C` switches back to diff.
	focused := focusPane(t, m)
	if !strings.Contains(focused.helpTextFor(focusPreview), "C diff") {
		t.Errorf("focused discussion pane bar = %q, want C diff", focused.helpTextFor(focusPreview))
	}
	_, openCmd := focused.Update(keyMsg(tea.KeyEnter))
	if openCmd == nil {
		t.Error("Enter in focused file discussion preview opened nothing")
	}

	back := paneKey(t, focused, runeKey('C'))
	if back.previewDiscussion || back.previewPath != target {
		t.Errorf("second C left discussion=%v path=%q, want diff of %q", back.previewDiscussion, back.previewPath, target)
	}

	// Moving cursor to another row while previewing a file discussion resets back to normal preview.
	m = paneKey(t, m, runeKey('a'))
	if m.previewDiscussion {
		t.Error("jumping to ABOUT.md left previewDiscussion=true")
	}

	// Works in the full-screen overlay too (when opened on a file row).
	ovBase := overlayModel(t, 40)
	ovBase = focusOnRow(t, ovBase, indexOfNameBySuffix(t, ovBase, ".go"))
	ov := openOverlay(t, ovBase)
	ov = pressOverlay(t, ov, runeKey('C'))
	if !ov.previewDiscussion || ov.previewKind != previewDocument {
		t.Errorf("C in overlay gave discussion=%v kind=%v, want file discussion document",
			ov.previewDiscussion, ov.previewKind)
	}
	ovBack := pressOverlay(t, ov, runeKey('C'))
	if ovBack.previewDiscussion {
		t.Error("second C in overlay did not return to diff")
	}
}
