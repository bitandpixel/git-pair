package tui

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// User-level TUI preferences live under ~/.config/git-pair/tui.json (or
// $XDG_CONFIG_HOME/git-pair/tui.json when XDG_CONFIG_HOME is set and absolute).
// Keeping them at the user level means a reviewer who hides the shortcut bar
// once keeps that choice across every repository and clone without dirtying any
// repository's git config.

// Prefs holds the user-level TUI preferences loaded when a review session starts.
type Prefs struct {
	// HideHelp hides the bottom shortcut bar when quiet (no active status
	// message, drift warning, or submit prompt) and gives its rows back to the
	// file list and preview.
	HideHelp bool
}

// PrefsResult is what loading user-level preferences returned, including any
// non-fatal note to show on the status line if the file was malformed.
type PrefsResult struct {
	Prefs Prefs
	Note  string
}

type prefsFile struct {
	ShowHelp *bool `json:"show_help,omitempty"`
}

// PrefsStore reads and writes a user-level TUI preferences file.
type PrefsStore struct {
	path string
}

// DefaultPrefsStore resolves the user's preferences file path, honouring
// XDG_CONFIG_HOME when set to an absolute path and falling back to
// ~/.config/git-pair/tui.json.
func DefaultPrefsStore() *PrefsStore {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" && filepath.IsAbs(xdg) {
		return &PrefsStore{path: filepath.Join(xdg, "git-pair", "tui.json")}
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return &PrefsStore{}
	}
	return &PrefsStore{path: filepath.Join(home, ".config", "git-pair", "tui.json")}
}

// NewPrefsStore points a store at an explicit file path, used by tests.
func NewPrefsStore(path string) *PrefsStore {
	return &PrefsStore{path: path}
}

// Path is the preferences file on disk, or empty when no config directory could
// be resolved.
func (s *PrefsStore) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// Load reads preferences from disk. A missing file returns the defaults with no
// note; an unreadable or malformed file returns the defaults and a note so the
// reviewer knows why their setting did not take effect.
func (s *PrefsStore) Load() PrefsResult {
	if s == nil || s.path == "" {
		return PrefsResult{}
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return PrefsResult{}
		}
		return PrefsResult{
			Note: fmt.Sprintf("could not read %s, so default TUI preferences are in use", s.path),
		}
	}
	if strings.TrimSpace(string(data)) == "" {
		return PrefsResult{}
	}
	var f prefsFile
	if err := json.Unmarshal(data, &f); err != nil {
		return PrefsResult{
			Note: fmt.Sprintf("%s is not valid JSON, so default TUI preferences are in use", s.path),
		}
	}
	var p Prefs
	if f.ShowHelp != nil {
		p.HideHelp = !*f.ShowHelp
	}
	return PrefsResult{Prefs: p}
}

// Save writes preferences atomically via a temporary file beside the target so
// an interrupted write cannot leave half a JSON file behind.
func (s *PrefsStore) Save(p Prefs) error {
	if s == nil || s.path == "" {
		return errors.New("no user config directory available")
	}
	showHelp := !p.HideHelp
	data, err := json.MarshalIndent(prefsFile{ShowHelp: &showHelp}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
