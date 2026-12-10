// Package tui implements the small review orchestration screen from PRD §14.
//
// Session is the headless half: it resolves the span, lists changed files, and
// tracks which ones the reviewer has looked at. It has no rendering or terminal
// dependency, so it is unit-testable without a TTY. tui.go is the Bubble Tea
// half that draws it and hands the terminal to external programs.
package tui

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"gitpair/internal/changeset"
	"gitpair/internal/git"
	"gitpair/internal/lifecycle"
	gitmodel "gitpair/internal/model"
	"gitpair/internal/reviewmark"
	"gitpair/internal/reviewops"
	"gitpair/internal/span"
)

// Options configures a review session.
type Options struct {
	Repo      *git.Repo
	Changeset changeset.Changeset
	Summary   lifecycle.Summary
	// Span is the starting span. Use span.Full() or span.SinceReview(n): the zero
	// Selector names the changeset base as both ends, which is not a span.
	Span span.Selector
	// Out receives the one-line summary printed after the session ends, so a
	// submission is visible in the normal screen once the alt screen is gone.
	// Defaults to os.Stdout.
	Out io.Writer
	// Trunk is the integration branch, passed so a stacked changeset's review submission can tell
	// a parent branch from the branch everything is measured against. The zero value says
	// "nobody resolved it", which records no parent rather than guessing one.
	Trunk changeset.DefaultBranchRef
	// Mouse is whether the session asks the terminal to report the wheel, and what to say about a
	// setting it could not read. ResolveMouse reads it from the repository; the zero value leaves
	// the wheel alone, which is what a caller that has not resolved it should get.
	Mouse MouseSetting
	// Prefs is where user-level TUI preferences (such as hiding the shortcut bar) are read from
	// and saved to. Nil uses DefaultPrefsStore() (~/.config/git-pair/tui.json or $XDG_CONFIG_HOME).
	Prefs *PrefsStore
	// Submit records a review verdict and is supplied by the caller rather than performed here. The review
	// screen and `git pair review submit` are two surfaces for one action, and a submission made here
	// directly would be a second path past the reviewer's own `pre-submit` hooks — the failure mode being
	// that a reviewer's check fires from the command line and not from the screen, which is the surface most
	// reviewers use.
	//
	// It is required. A nil Submit is a caller that has not wired the one path, and running the screen
	// without it would submit reviews nobody checked.
	Submit func(outcome gitmodel.Outcome) (reviewops.Result, error)
}

// Header is the session's identity line.
type Header struct {
	Title string
	// Base is the ref the spans on this screen measure against — the fetched copy of the integration
	// branch where `base:` names that branch or where the parent's work has landed — so the line agrees
	// with the span label beside it rather than naming a second base.
	Base string
	// ParentLanded names the changeset this one is stacked on when the destination already carries its
	// directory, and is empty when there is nothing to say. It is the fact the base's name no longer
	// carries: a child measured against the integration branch looks, in the base row alone, like a
	// changeset that never stacked on anything.
	ParentLanded string
	SpanLabel    string
}

// File is one changed file with its local review state.
type File struct {
	Path string
	// Key identifies the file's diff content within the current span. When the
	// key changes, the file has moved back to unreviewed (PRD §16).
	Key      string
	Reviewed bool
	// Change is what the span did to this file, which is git's answer and not a guess from the shape
	// of a diff. The tree wears its Sign, and the pane asks whether the file reads better as text.
	Change Change
	// MovedFrom is the path a rename left behind, empty for every other change. The tree says only
	// `~`; the pane names where the file came from, because "moved" without a where-from is half an
	// answer.
	MovedFrom string
	// Dirty says the working tree holds an uncommitted change at this path — staged, unstaged, or
	// untracked — on a live span, and is always false on a historical one. It is a different thing from
	// `Change`, which is what the span did: the span's ends are both commits, so nothing inside a span
	// is uncommitted. Dirty is about the reviewer's own hand on the file after the span ended, which is
	// what the tree marks magenta and what a reviewer comes back for.
	Dirty bool
	// OutsideSpan says this row is on the list because the working tree holds a change at this path and
	// the span has nothing to say about it: the file the reviewer stopped reading and wrote into, or the one
	// the reviewer created and never added. `Change` is git's answer about the span, and the honest answer
	// about these is that the span did nothing — so the row wears no sign, and no reviewed mark either.
	// The reviewed counter counts what the span changed, and a file that is not in the span has no patch in
	// it to have read. `Dirty` is the same fact on a row the span *did* change.
	OutsideSpan bool
	// Untracked says git has never been told about this path: no commit and no index entry hold it, so
	// `git diff <rev> -- <path>` prints nothing for it however full the file on disk is. Only an
	// OutsideSpan file can be asked, since a file the span changed is in a commit by definition. It is what
	// makes the pane ask git the other question about a file the reviewer created, and what sends Enter to
	// the editor: the only other side of such a file is nothing.
	Untracked bool
	// HasDiscussion says a mirrored per-file discussion exists at
	// changesets/<id>/discussion/<path>.md in the working tree.
	HasDiscussion bool
}

// Change is what a review span did to one file, read from git's own `--name-status`.
type Change int

const (
	// ChangeChanged is a modification: the common case, and the one the tree leaves unmarked.
	ChangeChanged Change = iota
	ChangeAdded
	ChangeDeleted
	// ChangeMoved is a rename whose content git also found changed. The patch is still the review, so
	// the pane keeps showing it.
	ChangeMoved
	// ChangeMovedWhole is git's R100: the same bytes under a new path, which is why the pane can read
	// it as a file instead of as a two-line argument about a path.
	ChangeMovedWhole
)

// Sign is the tree's one character for the change: `+`, `-`, `~`, or nothing for a modification.
func (c Change) Sign() string {
	switch c {
	case ChangeAdded:
		return "+"
	case ChangeDeleted:
		return "-"
	case ChangeMoved, ChangeMovedWhole:
		return "~"
	}
	return ""
}

// ReadsAsFile says whether the pane opens on the file's text rather than its patch. Two changes make
// the text the better first view: a file the span created, whose patch is one `+` on every line, and a
// rename whose bytes git found unchanged. Everything else has a patch worth reading, including a rename
// with edits — the edits are the reason it is under review.
func (c Change) ReadsAsFile() bool { return c == ChangeAdded || c == ChangeMovedWhole }

// Session is the review state the TUI renders.
type Session struct {
	repo    *git.Repo
	cs      changeset.Changeset
	summary lifecycle.Summary
	sel     span.Selector
	// trunk is the integration branch, kept so a submission can record a parent tip (PRD §21).
	trunk   changeset.DefaultBranchRef
	current span.Span
	files   []File
	// discussions holds the mirrored file and directory discussions discovered under
	// changesets/<id>/discussion/ on the most recent scan, keyed by repo-relative target
	// (files without a trailing slash, directories with one).
	discussions map[string]string

	// submit is the caller's one submission path, kept beside the session that carries the changeset it
	// acts on. See Options.Submit for why the screen does not submit for itself.
	submit func(gitmodel.Outcome) (reviewops.Result, error)

	// marks and markErr hold the resolved store, so a repository without a usable git directory
	// does not pay for it on every toggle.
	marks   *reviewmark.Store
	markErr error
	// Marks are persisted outside the working tree so a review can be resumed; see
	// internal/reviewmark for where and why. persisted is the set recorded against the commit
	// the *current* span ends at, re-read on every scan: `v` can bring the session back to a
	// span whose marks it made an hour ago, and the list it is rebuilding is the only place
	// those marks live.
	persisted reviewmark.Set
	// marksRead is how many of the marks in the list just built came off disk, and resumed is
	// that number as the session opened, which is what the opening status line reports.
	marksRead int
	resumed   int

	// ring holds every span this session has been in, in the order they were first
	// entered, and ringIdx is the stop it is standing on. `v` walks it; see StepSpan.
	ring    []span.Selector
	ringIdx int

	// drift holds the ref checkpoints that have moved since this span pinned them, as of the
	// last check. It is written on the update path only: the banner reads it, and a check
	// running off the event loop hands its answer back as a message rather than writing here.
	drift []span.Drift

	// measure is the ref this session's spans measure against: the recorded `base:` when the changeset
	// measures against something of its own, and the fetched copy of the integration branch when `base:`
	// names that branch or when the parent's work has landed (`changeset.BaseFor`). Every endpoint resolves
	// through it, so the file list, the preview and the header are one answer rather than three.
	measure string
	// parentLanded is the base's rule that the ref alone cannot carry: the id of the parent whose work the
	// destination already holds. Empty for a changeset the rule did not land.
	parentLanded string
}

// NewSession resolves the span and scans the changed files.
func NewSession(ctx context.Context, opts Options) (*Session, error) {
	s := &Session{
		repo: opts.Repo, cs: opts.Changeset, summary: opts.Summary, sel: opts.Span, trunk: opts.Trunk,
		submit: opts.Submit,
	}
	// The rule is read rather than just the ref, because the box says "the parent landed" beside the base,
	// and only the rule knows it. `Measure` is the answer that cannot fail: a repository git will not talk to
	// is measured against the base the record names, which is what this screen did before.
	b := changeset.Measure(ctx, opts.Repo, opts.Changeset, opts.Trunk, "")
	s.measure = b.Ref
	if b.ParentLanded {
		s.parentLanded = opts.Changeset.BaseChangeset
	}
	// A review session is open for as long as a reviewer is reading, and a review of frozen state is the
	// expensive failure: the reviewer's own `git fetch`, or a submission arriving in another clone, has to
	// be visible. The session already drops its own diff and document caches on a span toggle or a tool
	// handoff for the same reason (see reviewModel.forgetPatches); this is that rule at the git boundary,
	// and it is off for the whole session rather than at each boundary because the boundaries are many and
	// the saving here is not the one worth taking.
	//
	// It goes after the measure base is resolved on purpose. That base is settled once here and reused by
	// every span the session shows, so it is exactly the kind of answer a memo would keep; keeping it is
	// safe, because it names a ref rather than a commit, and the ref's answer is re-derived each Rescan.
	opts.Repo.Memoize(false)
	if err := s.Rescan(ctx); err != nil {
		return nil, err
	}
	s.resumed = s.marksRead
	s.seedRing()
	return s, nil
}

// seedRing puts the two common spans on the ring beside the one the session opened on, so
// the first press of `v` still reaches the unreviewed span and back (PRD §17.2). Custom
// spans join later; the ring grows rather than replacing that behaviour.
func (s *Session) seedRing() {
	s.ringIdx = s.noteSpan(s.sel)
	if s.CanToggleSpan() {
		s.noteSpan(span.Full())
		s.noteSpan(span.SinceReview(-1))
	}
}

// Rescan recomputes the span and file list, preserving review marks whose file
// content in the span has not changed.
func (s *Session) Rescan(ctx context.Context) error {
	sp, err := span.Resolve(ctx, s.repo, s.measure, s.summary, s.sel)
	if err != nil {
		return err
	}
	if err := s.scan(ctx, sp); err != nil {
		return err
	}
	s.sel = pinSelector(s.sel, sp)
	s.noteSpan(s.sel)
	s.setDrift(s.CheckDrift(ctx))
	return nil
}

// SetSpan moves the session to a span the reviewer chose, which is what `V`'s Enter does.
// Resolution happens before anything is replaced: a span git refuses leaves the session
// showing what it showed before, rather than caught half-way between two.
func (s *Session) SetSpan(ctx context.Context, sel span.Selector) error {
	sp, err := span.Resolve(ctx, s.repo, s.measure, s.summary, sel)
	if err != nil {
		return err
	}
	s.sel = pinSelector(sel, sp)
	if err := s.scan(ctx, sp); err != nil {
		return err
	}
	// The endpoints were pinned to where the refs point just now, so nothing about this span
	// has drifted yet.
	s.setDrift(nil)
	s.ringIdx = s.noteSpan(s.sel)
	return nil
}

// pinSelector writes the pins from a resolved span back into the selector that produced it.
// Without this the next rescan resolves the ref again and follows it, which is the quiet
// version of what requirements §13 exists to prevent: the ground would move under a review
// that is part way through. The checkpoint keeps its ref identity and only gains an OID, and
// drift is what compares the two.
func pinSelector(sel span.Selector, sp span.Span) span.Selector {
	if sel.Base.Kind == span.KindRef {
		sel.Base.OID = sp.Base.OID
	}
	if sel.Head.Kind == span.KindRef {
		sel.Head.OID = sp.Head.OID
	}
	return sel
}

// Selector is the span as it was chosen rather than as it resolved, which is what the
// picker seeds its pending endpoints from.
func (s *Session) Selector() span.Selector { return s.sel }

// scan rebuilds the file list for an already-resolved span.
func (s *Session) scan(ctx context.Context, sp span.Span) error {
	s.current = sp

	names, err := s.repo.ContentPathsChanged(ctx, sp.From, sp.To)
	if err != nil {
		return err
	}
	statuses := s.changeStatuses(ctx, sp)
	keys, err := s.diffKeys(ctx, sp)
	if err != nil {
		return err
	}
	previous := map[string]File{}
	for _, f := range s.files {
		previous[f.Path] = f
	}
	s.persisted = s.marksFor(ctx, sp.To)

	files := make([]File, 0, len(names))
	read := 0
	work := s.readWorkingTree(ctx, sp)
	discussions, _ := s.cs.FileDiscussions(s.repo)
	s.discussions = discussions
	inSpan := make(map[string]bool, len(names))
	for _, name := range names {
		key := keys[name]
		marked := false
		if old, ok := previous[name]; ok && old.Key == key {
			marked = old.Reviewed
		}
		if !marked && s.persisted.Has(name, key) {
			// Same file, same diff content as when it was marked — in an earlier session, or
			// in this one before `v` took the reviewer elsewhere. Anything else — new commit,
			// rebase, different span — keys differently and so stays unreviewed.
			marked, read = true, read+1
		}
		inSpan[name] = true
		files = append(files, File{Path: name, Key: key, Reviewed: marked,
			Change: statuses[name].Change, MovedFrom: statuses[name].From, Dirty: work.dirty[name],
			HasDiscussion: discussions[name] != ""})
	}
	s.files = append(files, workingOnlyFiles(work, inSpan, discussions)...)
	s.marksRead = read
	return nil
}

// workingOnlyFiles are the rows for paths the working tree holds a change at and the span has nothing to say
// about: the file the reviewer stopped reading and wrote a question into, and the file the reviewer created
// in order to write it. `diff --name-status` cannot list them, because a span's two ends are both commits
// and these changes are in neither. They are still the reviewer's own changes, made during this review, and
// a change with no row is a change nobody comes back for — so the tree holds a place for them, marked the
// same `Dirty` way, and counts them in nothing.
//
// The paths come out sorted because this list is what the tree flattens: `flattenTree` puts the files of one
// directory in path order whether or not the span named them, so the two kinds of row make one tree rather
// than two lists on one screen.
func workingOnlyFiles(work workingPaths, inSpan map[string]bool, discussions map[string]string) []File {
	var out []File
	for path := range work.dirty {
		if inSpan[path] {
			continue
		}
		out = append(out, File{
			Path: path, Dirty: true, OutsideSpan: true, Untracked: work.untracked[path],
			HasDiscussion: discussions[path] != "",
		})
	}
	slices.SortFunc(out, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// change is git's status for one path: what happened to it, and where a rename came from.
type change struct {
	Change Change
	// From is the old path, filled only for a rename or a copy.
	From string
}

// changeStatuses asks git what the span did to each file, keyed by the path the span leaves the file at
// — for a rename, the new path, which is the one the tree already lists.
//
// The signs follow git's own rename settings, the way the patch pane does: a clone with `diff.renames=false`
// is told `+` and `-` about a pair because that is what its `git diff` prints. The list of rows above does
// not follow them, and that is deliberate rather than an oversight — it runs `--no-renames` so no path can
// be missing because git found a lookalike, and the two readings still agree about which rows exist because
// the list decides that. Where git did report a rename, the path it left behind is a row the list carries
// and git spent its own status line on, so its sign is written here: the content that was there is gone from
// that path, whether or not git thinks it arrived somewhere else.
//
// It returns no error on purpose. A failure here costs the signs and leaves the patch pane as it was; the
// list above came from git already, and a failure there is the error the reviewer hears about.
func (s *Session) changeStatuses(ctx context.Context, sp span.Span) map[string]change {
	out, err := s.repo.Git(ctx, "diff", "--name-status", sp.From, sp.To)
	if err != nil {
		return nil
	}
	statuses := map[string]change{}
	for _, line := range splitLines(out) {
		fields := strings.Split(line, "\t")
		if len(fields) < 2 {
			continue
		}
		c := change{Change: changeOf(fields[0])}
		if len(fields) == 3 {
			// `R100<TAB>old<TAB>new`, or the copy form. The destination is the row git named; the origin is a
			// row the list carries because the content left it, and git spent its own line on the pair, so its
			// sign is written here. A copy leaves its source alone, so only a rename signs it as a deletion.
			c.From = fields[1]
			if strings.HasPrefix(fields[0], "R") {
				if _, ok := statuses[fields[1]]; !ok {
					statuses[fields[1]] = change{Change: ChangeDeleted}
				}
			}
		}
		statuses[fields[len(fields)-1]] = c
	}
	return statuses
}

// workingPaths is what the reviewer's own working tree holds, as of the scan that built the list. Both
// answers are nil where the question has no answer to give, and nil means the same thing twice: the screen
// says nothing about a working tree it has not been told about.
type workingPaths struct {
	// dirty is every path with an uncommitted change — staged, unstaged, or untracked.
	dirty map[string]bool
	// untracked is the subset of those paths git has never been told about, and so the subset that
	// `git diff <rev> -- <path>` is silent about however full the file on disk is.
	untracked map[string]bool
}

// readWorkingTree asks the two questions the working tree answers, once per scan.
//
// A historical span has neither. Its ends are both commits, so the working tree is not part of what is on
// screen: an uncommitted change belongs to whatever the reviewer is doing now, and hanging it on a span
// three submissions back would report it as work inside a span that cannot contain it. The pane leaves its
// own working section out over history for the same reason.
//
// A failure asks for nothing. It is `changeStatuses`'s rule: these are annotations on a list git already
// answered for, and a reviewer who could not be told the change signs is not being told a worse thing here.
// The cost is that a failed read reads as "no edits anywhere", which is why the reads are whole-tree rather
// than one per file.
func (s *Session) readWorkingTree(ctx context.Context, sp span.Span) workingPaths {
	if sp.Historical() {
		return workingPaths{}
	}
	dirty, err := s.repo.DirtyPaths(ctx)
	if err != nil {
		return workingPaths{}
	}
	untracked, err := s.repo.UntrackedPaths(ctx)
	if err != nil {
		// The rows can stand without this: it decides how a new file is *shown*, not whether the row is on
		// the list, and a file that is not in fact new reads the same against the revision either way.
		untracked = map[string]bool{}
	}
	return workingPaths{dirty: dirty, untracked: untracked}
}

// changeOf reads git's status letter. An unknown letter is a modification: a sign has to be earned, and
// a status this code has not read says nothing about what changed.
func changeOf(status string) Change {
	if status == "" {
		return ChangeChanged
	}
	switch status[0] {
	case 'A':
		return ChangeAdded
	case 'D':
		return ChangeDeleted
	case 'R':
		if status[1:] == "100" {
			return ChangeMovedWhole
		}
		return ChangeMoved
	}
	return ChangeChanged
}

// Reload re-derives the lifecycle state and rescans. Called after an external
// process may have changed the repository, per PRD §15.
func (s *Session) Reload(ctx context.Context) error {
	summary, err := lifecycle.SummarizeHEAD(ctx, s.repo, s.cs.Slug, s.cs.Base)
	if err != nil {
		return err
	}
	s.summary = summary
	if err := s.Rescan(ctx); err != nil {
		return err
	}
	// The presets can become available while an external tool is open — the first review
	// submission does that — and the ring has to know about them by the time `v` is next
	// pressed. Seeding is idempotent, so this only adds stops that were not there.
	s.seedRing()
	return nil
}

// StepSpan moves to the next span this session has been in, wrapping: the span it opened on, the two
// presets, and any span the reviewer chose with `V`. Walking the ring is what makes a custom span
// reachable again without opening the picker, and the presets stay reachable from a custom span rather
// than being replaced by it.
//
// It is a walk out of every stop, including a read-only one, and that is the whole contract: the same
// press means "next", so a reviewer can learn where a keypress lands. Two rules lived here before and
// were removed. Escaping unconditionally out of a historical span closed a loop that made the *second*
// historical stop unreachable ("stuck cycling"); making that escape conditional on a refusal made the
// next `v` land somewhere different depending on what happened a few keystrokes ago, which is the same
// unpredictability with extra steps. Reaching a span you can review is `V`'s job -- its head column
// always offers `Current` -- and the walk reaches every live stop anyway.
//
// A stop that no longer resolves -- the tag it named was deleted, the branch was force-pushed away,
// the review commit was rewritten off the branch by a rebase -- is passed over, and reported in
// StepResult.Skipped. Blocking there would
// make one dead stop a wall: the same press would fail the same way forever, with `V` the only way
// past. Skipping is safe because SetSpan resolves before it replaces anything, so a stop that fails
// leaves the session exactly where it was and the next candidate is a whole span, never half of one.
// The stop stays on the ring: a tag that comes back is a stop again.
//
// What this does not do is tolerate the rewrite. A session can be asked to paint history that no
// longer belongs to the branch, and it will -- painting a span is not a verdict. The gate is what
// refuses rewritten history: `git pair check` tests the approved `Review-Head` against this line
// before a merge is licensed (PRD §12).
func (s *Session) StepSpan(ctx context.Context) (StepResult, error) {
	total := len(s.ring)
	res := StepResult{Pos: s.ringIdx + 1, Total: total}
	if total < 2 {
		return res, fmt.Errorf("this session has only been in this span so far \u2014 V chooses another")
	}

	var why error
	for i := 0; i < total; i++ {
		target := (s.ringIdx + 1 + i) % total
		if target == s.ringIdx {
			continue // where the session is standing is not somewhere to step to
		}
		err := s.SetSpan(ctx, s.ring[target])
		if err == nil {
			res.Pos = s.ringIdx + 1
			return res, nil
		}
		if why == nil {
			why = err
		}
		res.Skipped = append(res.Skipped, SkippedStop{Selector: s.ring[target], Reason: err.Error()})
	}
	if why == nil {
		why = fmt.Errorf("no other span to step to")
	}
	return res, why
}

// StepResult is where a step landed.
type StepResult struct {
	// Pos and Total are the stop it landed on and how many there are, 1-based, which is how the
	// status line says it: "3 of 4".
	Pos, Total int
	// Skipped are the stops the step passed over because they no longer resolve, in the order it met
	// them. Reporting them is the whole deal: silently skipping would look like a shorter ring, and a
	// reviewer would go looking for the span that is really still there.
	Skipped []SkippedStop
}

// SkippedStop is a span the step could not enter, with git's reason.
type SkippedStop struct {
	Selector span.Selector
	Reason   string
}

// SpanPosition is the stop the session stands on, 1-based, and how many stops there are.
func (s *Session) SpanPosition() (pos, total int) { return s.ringIdx + 1, len(s.ring) }

// SpanRing is the spans on the ring in the order `v` walks them.
func (s *Session) SpanRing() []span.Selector { return s.ring }

// noteSpan records a chosen span as a stop on the ring and says where it sits. It does not
// move the session's position: a rescan after an external tool closed is not a visit, and
// counting it as one would fill the ring with near-duplicates.
func (s *Session) noteSpan(sel span.Selector) int {
	key := sel.Key()
	for i, existing := range s.ring {
		if existing.Key() == key {
			return i
		}
	}
	s.ring = append(s.ring, sel)
	return len(s.ring) - 1
}

// --- drift ------------------------------------------------------------------

// Drifted is the named-ref endpoints that have moved since this span pinned them, as of the
// last check. It is empty for a span without a ref endpoint, and it is a report rather than
// a change: the span stays on the commit the reviewer chose (requirements §13).
func (s *Session) Drifted() []span.Drift { return s.drift }

// CheckDrift asks git where the span's named-ref endpoints point now and returns the ones
// that have moved. It changes nothing and remembers nothing: a session asks when it can
// afford to, and stores the answer on the update path so the render path never reads what a
// goroutine wrote. A span with no ref endpoint asks git nothing.
//
// A ref that no longer resolves is not drift — there is nothing to refresh to, and the pin is
// still the commit the reviewer chose — so the answer is "nothing has moved" rather than an
// alarm about a span that is still exactly what was asked for.
func (s *Session) CheckDrift(ctx context.Context) []span.Drift {
	if !s.current.TracksRefs() {
		return nil
	}
	moved, err := s.current.Drift(ctx, s.repo)
	if err != nil {
		return nil
	}
	return moved
}

// setDrift stores the answer from a check.
func (s *Session) setDrift(moved []span.Drift) { s.drift = moved }

// ErrNothingMoved is `r` on a span whose refs are all where the reviewer chose them. It is a sentinel
// rather than a bare error because the caller has two different jobs with the same answer: reporting it,
// and still re-reading the half of the screen that is not a ref — the working tree.
var ErrNothingMoved = errors.New("nothing has moved")

// RefreshDrift moves every drifted ref endpoint to where its ref points now and recomputes
// the span. It is `r`, and it is the only way an endpoint moves without the reviewer choosing
// a different span (requirements §14). It reports what moved and how many reviewed marks
// stopped applying: a mark is keyed on the commit the span ends at and on each file's diff
// within it, so a span that now compares different commits simply matches nothing it matched
// before — which is the honest outcome, and why the count is reported rather than hidden.
//
// The stop on the span ring is rewritten in place. The reviewer chose `main`, not
// `main at abc123`, and `main` is what they should step back onto.
func (s *Session) RefreshDrift(ctx context.Context) (moved []span.Drift, reset int, err error) {
	if len(s.drift) == 0 {
		return nil, 0, fmt.Errorf("%w since this span was chosen", ErrNothingMoved)
	}
	next := s.current
	for _, d := range s.drift {
		if next, err = next.RefreshRef(ctx, s.repo, d.Name); err != nil {
			return nil, 0, err
		}
	}
	before, _ := s.Count()
	sel := pinSelector(s.sel, next)
	s.sel = sel
	if err := s.scan(ctx, next); err != nil {
		return nil, 0, err
	}
	if s.ringIdx < len(s.ring) {
		s.ring[s.ringIdx] = sel
	}
	moved = s.drift
	s.setDrift(nil)
	after, _ := s.Count()
	if before > after {
		reset = before - after
	}
	return moved, reset, nil
}

// CanToggleSpan reports whether an unreviewed span is available.
func (s *Session) CanToggleSpan() bool { return len(s.summary.Reviews) > 0 }

// Unreviewed reports whether the session is showing what is actually unreviewed: everything
// after the newest submission, against the working tree. A review further back as the base is a
// different span and keeps the label it resolved to, because "unreviewed" over a span that
// starts three submissions back is a claim the header has no way to take back. The predicate
// is the newest review rather than "some review": after a submission, the span that named the
// previous newest one by index stops being the unreviewed span, and says so.
func (s *Session) Unreviewed() bool {
	latest := len(s.summary.Reviews) - 1
	if latest < 0 {
		return false
	}
	return s.current.Head.Kind == span.KindWorkingTree &&
		s.current.Base.Kind == span.KindReview &&
		s.current.Base.ResolvedIndex == latest
}

// Span is the resolved span being reviewed.
func (s *Session) Span() span.Span { return s.current }

// Files is the list the tree draws: the files the span changed, in git's order, followed by the rows the
// working tree put there because the reviewer changed a file the span never touched (see
// File.OutsideSpan). The reviewed counter counts the first group alone.
func (s *Session) Files() []File { return s.files }

// fileAt is the list's answer about one path: the row it holds for that exact path, and whether it holds one
// at all. The screen asks the list rather than git, because the list is what put the row on screen and the
// pane beside it has to agree with the row it is describing.
func (s *Session) fileAt(path string) (File, bool) {
	for _, f := range s.files {
		if f.Path == path {
			return f, true
		}
	}
	return File{}, false
}

// Toggle flips the reviewed mark for index i. A file outside the span has no mark to flip: it is on the list
// because of what the working tree holds, and there is no patch of it in this span to have read. The screen
// refuses the keystroke; this is the same rule where the state lives.
func (s *Session) Toggle(i int) {
	if i < 0 || i >= len(s.files) || s.files[i].OutsideSpan {
		return
	}
	s.files[i].Reviewed = !s.files[i].Reviewed
}

// SetReviewedUnder marks or clears every file the span changed under dir, a repository-relative directory
// path ending in its separator. A directory has no state of its own: the store keeps an answer per file
// and the counter counts files, so marking a directory means marking everything inside it — folded
// or not, since a fold is a way of looking at the list rather than a claim about what has been read. The
// files the working tree put on the list are not among them: no keystroke marks a file reviewed that has no
// patch in this span. It returns how many files changed state, which is how the screen can say what one
// keystroke did to rows the reviewer cannot currently see.
func (s *Session) SetReviewedUnder(dir string, reviewed bool) int {
	changed := 0
	for i := range s.files {
		if s.files[i].Reviewed == reviewed || s.files[i].OutsideSpan || !isUnder(s.files[i].Path, dir) {
			continue
		}
		s.files[i].Reviewed = reviewed
		changed++
	}
	return changed
}

// Count returns reviewed and total file counts. The rows the working tree put on the list are not in the
// total: the counter says how much of the *span* has been read, and a file the span did not change is not
// part of what there is to read in it.
func (s *Session) Count() (reviewed, total int) {
	for _, f := range s.files {
		if f.OutsideSpan {
			continue
		}
		total++
		if f.Reviewed {
			reviewed++
		}
	}
	return reviewed, total
}

// Header renders the identity line.
func (s *Session) Header() Header {
	return Header{Title: s.cs.Slug, Base: s.measure, ParentLanded: s.parentLanded,
		SpanLabel: s.current.Label}
}

// AboutPath is the changeset's ABOUT.md, relative to the repository root.
func (s *Session) AboutPath() string { return s.cs.AboutPath() }

// DiscussionPath is the changeset's DISCUSSION.md, relative to the repository root. The box lists
// the row whether or not the file exists, so this is asked for before the file is ever written.
func (s *Session) DiscussionPath() string { return s.cs.DiscussionPath() }

// Discussions returns the mirrored file and directory discussions discovered in the
// working tree on the last scan, keyed by repo-relative target path.
func (s *Session) Discussions() map[string]string { return s.discussions }

// FileDiscussionPath maps a repository-relative file or directory path to its mirrored
// discussion file under changesets/<id>/discussion/.
func (s *Session) FileDiscussionPath(path string) (string, error) {
	return s.cs.FileDiscussionPath(path)
}

// HasVersionAt reports whether path existed in rev. It is what separates a document the span
// rewrote from one the span invented, which is the difference between a diff with two sides
// and a diff against nothing.
func (s *Session) HasVersionAt(ctx context.Context, rev, path string) bool {
	return s.repo.PathExistsAt(ctx, rev, path)
}

// maxPreviewBytes bounds what a preview pane may carry. A patch longer than this is a file to
// open in the difftool, not one to read in a side column.
const maxPreviewBytes = 256 << 10

// Patch is one path's diff across the session's span, in git's own colours.
//
// The preview shows these bytes and adds nothing to them, which is deliberate: PRD §3 rules out
// building a diff renderer, and the way to show a diff without becoming one is to show git's.
type Patch struct {
	Lines   []string // git's coloured output, verbatim
	Added   int      // from git's numstat; -1 when git reported a binary file
	Deleted int
	Capped  bool   // longer than a preview can carry
	Err     string // why there is no patch, if there is none
}

// Patch asks git for one path's diff across the current span. The path may name a directory, which
// is what a directory row previews and diffs: git takes it as a pathspec and answers for every file
// the span changed under it.
//
// It returns no error: a preview that cannot be drawn is a line in the pane, not a problem the
// reviewer has to handle, and this runs in the background while they keep moving the cursor.
func (s *Session) Patch(ctx context.Context, path string) Patch {
	return s.diff(ctx, s.current.From, s.current.To, path)
}

// WorkingPatch is the reviewer's own uncommitted edits to a file, measured from the revision
// under review rather than from the span's start. The order is the whole point: whatever sits
// between the span's ends is the author's work, so whatever sits after its end is the reviewer's.
//
// Those bytes look like any other diff, which is why the pane prints them under a caption naming who
// they belong to, and why the reviewed counter keeps counting the span alone. It is also the same working
// tree the difftool opens, so an edit made there shows up here.
//
// A file git has never tracked is asked about the other way, because git will not compare what it does not
// track (see untrackedPatch).
//
// An empty patch is the ordinary case: most files carry no reviewer edits.
func (s *Session) WorkingPatch(ctx context.Context, path string) Patch {
	if f, ok := s.fileAt(path); ok && f.Untracked {
		return s.untrackedPatch(ctx, path)
	}
	return s.diff(ctx, s.current.To, "", path)
}

// Document is one thing the reviewer reads rather than diffs: ABOUT.md or DISCUSSION.md. Its text is
// the file's own lines, not a diff of them -- a changeset document is prose the reviewer is being
// asked to read, and diffing it against nothing would show every line as added.
//
// The text comes from the working tree, which is the same file `e` opens. Over a historical span that is
// not the file that span contains, so the pane says so above it rather than quietly showing history that
// is not there -- the same reason the editor is refused over history and the diff is not.
type Document struct {
	Sections []DocSection
	// Missing is the answer "that file is not there yet", as opposed to a read that failed: the box's
	// two document rows are listed whatever the working tree holds, so the pane says which of the two
	// this is and names the key that writes the file.
	Missing bool
	Capped  bool   // longer than a preview can carry
	Err     string // why there is nothing to read, if there is none
}

// DocSection is one file's text inside a Document. A document is one file -- ABOUT.md or
// DISCUSSION.md -- and the pane's title already says which, so nothing here carries a name: the
// section exists so a document's text is a list of lines the pane can number, not a blob.
type DocSection struct {
	Lines []string
}

// Document reads one changeset document.
func (s *Session) Document(ctx context.Context, path string) Document {
	var doc Document
	data, err := os.ReadFile(absPath(s.repo.Dir, path))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// Not an error worth the word: the box's document rows offer to write the file, so
			// "there is none yet" is the answer the reviewer was looking for.
			doc.Missing = true
			doc.Err = path + " does not exist yet"
			return doc
		}
		doc.Err = err.Error()
		return doc
	}
	if len(data) > maxPreviewBytes {
		// What fits, rather than nothing: a document the pane has part of is still the document
		// the reviewer is deciding whether to go and open.
		cut := strings.LastIndex(string(data[:maxPreviewBytes]), "\n")
		if cut < 0 {
			cut = maxPreviewBytes
		}
		data, doc.Capped = data[:cut], true
	}
	doc.Sections = []DocSection{{Lines: splitLines(string(data))}}
	return doc
}

// FileContent reads one file's text at the span's head, which is the same revision the patch's new side
// comes from. The working tree is deliberately not it: the reviewer's own uncommitted edits belong to the
// "you" section of a patch, and an editor view that folded them in quietly would show the reviewer their
// own typing back as reviewed content.
//
// It returns no error, for the same reason `Patch` does: a pane that cannot be drawn is a line in the
// pane, not a problem the reviewer has to handle.
func (s *Session) FileContent(ctx context.Context, path string) Document {
	var doc Document
	text, err := s.repo.ShowFile(ctx, s.current.To, path)
	if err != nil {
		doc.Err = err.Error()
		return doc
	}
	if strings.IndexByte(text, 0) >= 0 {
		// git's blob is bytes, not text. The pane has nothing to draw, and the two things worth doing
		// with a binary both start with a key: `e` and `d`.
		doc.Err = path + " is not text"
		return doc
	}
	if len(text) > maxPreviewBytes {
		cut := strings.LastIndex(text[:maxPreviewBytes], "\n")
		if cut < 0 {
			cut = maxPreviewBytes
		}
		text, doc.Capped = text[:cut], true
	}
	doc.Sections = []DocSection{{Lines: splitLines(text)}}
	return doc
}

// docLines is how much text a Document carries, which is what the pane counts in its header.
func docLines(doc Document) int {
	n := 0
	for _, sec := range doc.Sections {
		n += len(sec.Lines)
	}
	return n
}

// splitLines is what a file's text becomes: a line for each line, with the empty one at the end of a file
// ending in a newline dropped rather than drawn.
func splitLines(text string) []string {
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// diff asks git for one path's two-way diff, in colour. With one revision the other side is the
// working tree.
func (s *Session) diff(ctx context.Context, from, to, path string) Patch {
	revs := []string{from}
	if to != "" {
		revs = append(revs, to)
	}
	return s.patch(ctx, gitDiff{after: append(revs, "--", path)})
}

// untrackedPatch is git's answer about a file git has never been told about: the whole file as an addition,
// from /dev/null to the bytes on disk.
//
// The call behind every other patch on this screen — `git diff <rev> -- <path>` — prints nothing for such a
// path, because git compares only what it tracks. For the row this pane is showing that is the wrong answer:
// a file the reviewer created is on the list *because* of what is on disk, and a pane with nothing in it
// would contradict the row above it. `--no-index` is git's own way of comparing an untracked path, and its
// empty side is the same /dev/null git prints for any file a diff creates.
func (s *Session) untrackedPatch(ctx context.Context, path string) Patch {
	return s.patch(ctx, gitDiff{after: []string{"--no-index", "--", devNull, path}, differsIsExit1: true})
}

// devNull is git's own name for the empty side of a patch, spelled as git spells it in its output rather than
// as the host filesystem names it: `--- /dev/null` is what git prints for a created file on every platform.
const devNull = "/dev/null"

// gitDiff is one `git diff` invocation: everything that comes after `diff` itself, revisions and pathspec
// alike, so that the two forms the screen asks for differ in their arguments and nowhere else.
type gitDiff struct {
	after []string
	// differsIsExit1 is the `--no-index` wrinkle: that form exits 1 to say the two sides differ, which is
	// its answer rather than a failure. It is the same code git gives a path it cannot read, which is why
	// the bytes decide between the two below, and not the code on its own.
	differsIsExit1 bool
}

// patch runs one git diff for one path and turns its bytes into the pane's answer.
func (s *Session) patch(ctx context.Context, req gitDiff) Patch {
	show := append([]string{"-c", "core.quotePath=false", "diff",
		"--no-ext-diff", "--no-textconv", "--color=always"}, req.after...)
	out, err := s.gitDiffOut(ctx, show, req.differsIsExit1)
	if err != nil {
		return Patch{Err: err.Error()}
	}
	p := Patch{Added: -1, Deleted: -1}
	if len(out) > maxPreviewBytes {
		cut := strings.LastIndex(out[:maxPreviewBytes], "\n")
		if cut < 0 {
			cut = maxPreviewBytes
		}
		out, p.Capped = out[:cut], true
	}
	if out != "" {
		p.Lines = strings.Split(out, "\n")
	}
	// The counts come from git rather than by counting these lines, so a capped patch still
	// reports the file's real size — and so that a directory, whose numstat is one line per file
	// under it, reports the subtree's size rather than the first file's. This call needs no
	// `--no-textconv` whatever the patch above it needed: git works numstat out from the two sides
	// it is comparing, not from what a `textconv` filter turns them into, so a filter that hides a
	// change from the patch cannot move these counts, and the size beside the path stays a
	// description of the diff beneath it.
	numstat := append([]string{"diff", "--no-ext-diff", "--numstat"}, req.after...)
	num, err := s.gitDiffOut(ctx, numstat, req.differsIsExit1)
	if err == nil {
		// Unknown stays -1, which is what leaves the header without a size to show: no diff at all,
		// or a binary in the patch.
		if added, deleted, ok := sumNumstat(num); ok {
			p.Added, p.Deleted = added, deleted
		}
	}
	return p
}

// gitDiffOut runs one form of `git diff` and keeps its bytes, taking `--no-index`'s exit 1 for what it is —
// the two sides differ — wherever it produced output to show for that. Silence with the same code is the
// other thing git means by it: a path it cannot read.
func (s *Session) gitDiffOut(ctx context.Context, args []string, differsIsExit1 bool) (string, error) {
	out, err := s.repo.Git(ctx, args...)
	if err != nil && differsIsExit1 && out != "" && git.ExitCode(err) == 1 {
		return out, nil
	}
	return out, err
}

// sumNumstat adds git's per-file numstat counts: one file for a path, the whole subtree for a
// directory. A binary file reports "-" for both sides and has no size to add, so the answer is that
// the patch has no countable size at all rather than the total of the text files alone — a number
// about some of the files, read as a number about all of them, is the worse mistake of the two.
func sumNumstat(out string) (added, deleted int, ok bool) {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		a, errA := strconv.Atoi(fields[0])
		d, errD := strconv.Atoi(fields[1])
		if errA != nil || errD != nil {
			return 0, 0, false
		}
		added, deleted, ok = added+a, deleted+d, true
	}
	return added, deleted, ok
}

// Changeset is the changeset under review.
func (s *Session) Changeset() changeset.Changeset { return s.cs }

// Repo is the repository under review.
func (s *Session) Repo() *git.Repo { return s.repo }

// Trunk is the integration branch as the caller resolved it, possibly the zero value.
func (s *Session) Trunk() changeset.DefaultBranchRef { return s.trunk }

// Summary is the derived lifecycle state, needed to submit from the TUI.
func (s *Session) Summary() lifecycle.Summary { return s.summary }

// UnreviewedCount is how many files still need attention.
func (s *Session) UnreviewedCount() int {
	reviewed, total := s.Count()
	return total - reviewed
}

// diffKeys hashes each changed file's diff section, so a review mark can be
// invalidated when that file's diff changes. One `git diff` call covers every
// file, and the sections are split on the same `diff --git` boundary git emits.
func (s *Session) diffKeys(ctx context.Context, sp span.Span) (map[string]string, error) {
	out, err := s.repo.Git(ctx, "diff", "--no-color", "--no-ext-diff", "--no-textconv", sp.From, sp.To)
	if err != nil {
		return nil, err
	}
	keys := map[string]string{}
	var section []string
	var path string
	flush := func() {
		if path == "" {
			return
		}
		sum := sha256.Sum256([]byte(strings.Join(section, "\n")))
		keys[path] = hex.EncodeToString(sum[:8])
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			flush()
			section, path = nil, pathFromDiffGit(line)
			continue
		}
		if len(section) == 0 && strings.HasPrefix(line, "+++ ") {
			// Prefer the post-image name; it is unambiguous for renames.
			p := strings.TrimPrefix(line, "+++ ")
			if strings.HasPrefix(p, "b/") {
				p = p[2:]
			}
			if p != "/dev/null" {
				path = p
			}
			continue
		}
		section = append(section, line)
	}
	flush()
	return keys, nil
}

// pathFromDiffGit extracts the b-side path from a `diff --git a/x b/x` header.
func pathFromDiffGit(line string) string {
	rest := strings.TrimPrefix(line, "diff --git ")
	i := strings.LastIndex(rest, " b/")
	if i < 0 {
		return ""
	}
	return rest[i+3:]
}

// store resolves the mark store for this changeset, remembering a failure so a
// repository without a usable git directory does not pay for it on every toggle.
func (s *Session) store(ctx context.Context) (*reviewmark.Store, error) {
	if s.marks != nil || s.markErr != nil {
		return s.marks, s.markErr
	}
	gitDir, err := s.repo.GitDir(ctx)
	if err == nil {
		s.marks, s.markErr = reviewmark.New(gitDir, s.cs.Slug)
	} else {
		s.markErr = err
	}
	return s.marks, s.markErr
}

// marksFor reads the marks recorded against a commit. Failing to find or read them is not a
// reason to refuse to open a review, so this reports nothing.
func (s *Session) marksFor(ctx context.Context, commit string) reviewmark.Set {
	store, err := s.store(ctx)
	if err != nil {
		return nil
	}
	set, err := store.Load(commit)
	if err != nil || len(set) == 0 {
		return nil
	}
	return set
}

// SaveMarks writes the reviewer's answers for this span against the commit under review. Every file in the
// span is answered, not only the marked ones: clearing a mark has to overwrite what was stored, or the mark
// would reappear next session. The rows the working tree put on the list are not answered at all: they have
// no diff key to key a mark by, and a mark against nothing would come back as one on whatever file later
// arrives at that path.
func (s *Session) SaveMarks(ctx context.Context) error {
	store, err := s.store(ctx)
	if err != nil {
		return err
	}
	answers := make([]reviewmark.Answer, 0, len(s.files))
	for _, f := range s.files {
		if f.OutsideSpan {
			continue
		}
		answers = append(answers, reviewmark.Answer{Path: f.Path, Key: f.Key, Reviewed: f.Reviewed})
	}
	return store.Save(s.current.To, answers)
}

// Resumed is how many marks came from an earlier session.
func (s *Session) Resumed() int { return s.resumed }
