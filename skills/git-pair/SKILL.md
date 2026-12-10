---
name: git-pair
description: Use when working in a repository whose changes go through git-pair review — creating a changeset, keeping ABOUT.md current, and handing work to a human reviewer with `git pair`. Covers the author-side loop and the exit-code and JSON contracts.
---

# git-pair

git-pair puts a thin review protocol on top of ordinary git commits and files. It does not
replace git, your editor, your difftool, or your forge. It writes no merge, rewrites no history, moves no
ref, and pushes nothing.

Review state is derived, never stored. `changesets/<id>/` holds `ABOUT.md` — the change described —
and `DISCUSSION.md`, the one file that accumulates what review cycles talk about;
lifecycle transitions are commits carrying `Review-*` trailers; a changeset is landed when the destination
branch carries `changesets/<id>/`, which is the whole record — git-pair writes no ref at landing, so a clone
needs no special fetch to answer "did this land". A squash or a cherry-pick keeps the content and destroys
the ancestry, so the `Review-*` trailers and the intermediate review diffs are gone from the destination and
`status` reports `reviewed: false` with an empty chain. Where a repository squashes, `git pair change tidy`
moves the directory to `changesets/.landed/<id>/` in a commit, on a branch that still holds the chain, before
that branch is deleted. There is no state file and no queue file, so `status` cannot be stale and a deleted
branch cannot orphan a queue entry.

## Roles

Two roles share one repository, and the commands answer different questions. Keep them straight.

- **Author** — writes the change. Usually the agent. `git pair init`, then `change ready |
integrate | unready | abandon | wait | feedback | discussion`, with `change stack` and `change combine` as the exits
  from a branch carrying two changesets, plus the reads: `status`, `queue`, `diff`,
  `review history`, `check`. `change tidy` belongs to whoever maintains trunk, not to this loop.
- **Reviewer** — a human. `review open | reopen | about | discussion | submit`.

Do not cross the line:

- Never run `review submit`, in any form, and never approve your own work. Nothing in git-pair checks
  who ran it — identity is out of scope — so keeping approval on the human side is your discipline.
- There is no landing command to run. The final merge into the destination is the landing, and it is ordinary git
  run manually by the destination owner or their automation/CI; git-pair reads the landing from the destination's tree
  afterwards.
- Never run `review open`, `review reopen`, `review about` or `review discussion`. They are the reviewer's
  half of the loop, and they need a terminal: against a pipe or a file they refuse with exit 2. Read and write
  `ABOUT.md` and `DISCUSSION.md` directly — they are ordinary files — and reach the conversation with
  `git pair change discussion`, which needs no terminal. `review history` is the one `review` command an author
  runs, because it is a read.

## The loop

```bash
git pair init --base main            # once, on a named branch
# fill in changesets/<id>/ABOUT.md, implement, commit with ordinary git
git pair change ready                # the handoff: this is how you ask for review
git pair change wait --fetch --json  # block until the reviewer acts; exits 1 on --timeout
git pair change feedback             # the submission that answered: DISCUSSION.md, ABOUT.md, code edits
# address it, commit normally
git pair change ready                # back into the queue
git pair check                       # the gate; its exit code is the answer
git pair change integrate            # only when the merge is somebody else's job: a request, in a commit
```

`change ready` **is** the handoff. Do not also ask the user to review the change; the queue and the
review screen are where a reviewer finds it.

Implement and commit with ordinary git. git-pair has no add, no commit, no branch command, and none
is coming.

## The commands you run

| Command                                 | What it is for                                                                                                                                                                                                                                                                                                                                  |
| --------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `git pair init --base <ref>`            | creates `changesets/<id>/` with `CHANGESET.yaml` and a scaffolded `ABOUT.md`, then commits them. Commits only the changeset directory, so staged work elsewhere stays staged. `--parent <branch>` stacks the changeset instead of naming a base                                                                                                 |
| `git pair change stack --base <branch>` | the two exits from a branch carrying more than one unlanded changeset, with `change combine --into <id>`: record the stack link, or fold two directories into one and archive the other. `--changeset <id>` answers the same question for one command                                                                                           |
| `git pair change ready`                 | hands off. Checks, in order: clean working tree, `ABOUT.md` exists, the repository has commits, no blocking surviving review additions                                                                                                                                                                                                          |
| `git pair change unready`               | withdraws the offer when the work is not finished after all. Do it before continuing, rather than leaving a reviewer looking at a stale offer. It withdraws a declaration too                                                                                                                                                                   |
| `git pair change integrate`             | declares the approved head ready to be merged, as one marker commit. It merges nothing, pushes nothing and writes no ref, and it refuses anything `check` refuses — so run it after a passing gate, never instead of it. Not needed when a person does the merge by hand                                                                        |
| `git pair change abandon`               | ends the changeset. Terminal: `change ready`, `change unready` and `review submit` refuse against it afterwards                                                                                                                                                                                                                                 |
| `git pair change tidy [<id>…]`          | moves the directory of a changeset the destination already holds to `changesets/.landed/<id>/`, as one commit of renames on this branch — trunk housekeeping, run by whoever maintains trunk. A landed parent whose child is still open moves, and the run notes the branch whose changeset records it as its base. `--all-landed`, `--dry-run` |
| `git pair change wait`                  | blocks while the changeset is `READY` and exits the moment it becomes `BLOCKED`, `FEEDBACK` or `APPROVED`. Read-only, non-interactive. `--fetch` first, so a review submitted in another clone ends the wait; `--interval` (default `10s`) and `--timeout` are go durations                                                                     |
| `git pair change feedback`              | the most recent submission as a diff (`review^..review`): `DISCUSSION.md`, `ABOUT.md` edits and reviewer code edits together. `--stat`, `--name-only` to scope it                                                                                                                                                                               |
| `git pair change discussion [path]`     | writes `changesets/<id>/DISCUSSION.md` — or `changesets/<id>/discussion/<path>.md` when a path is given — from the scaffold when absent and says whether it wrote it or found it. The author's route to the conversation: non-interactive, opens nothing, needs no terminal, because an author may not run `review discussion`                  |
| `git pair status`                       | derived state, the reason for it, and a `next_action`. Observing, not deciding                                                                                                                                                                                                                                                                  |
| `git pair queue`                        | every branch whose changeset is `READY`, longest wait first, read from the repository rather than the checkout; plus the approved work whose author asked for the merge                                                                                                                                                                         |
| `git pair diff`                         | the whole changeset, or a span. `--stat` and `--tool` included                                                                                                                                                                                                                                                                                  |
| `git pair review history`               | the review submissions only, indexed from `0`, each naming the commit it reviewed                                                                                                                                                                                                                                                               |
| `git pair check`                        | asserts integration-readiness. Deciding, not observing. Reports `integrating` beside the verdict, so CI gates on `.ready and .integrating`                                                                                                                                                                                                      |

Every command takes `--json` and `--default-branch <ref>`. Pass `--default-branch` in CI: a job that
cloned with `init` and one `fetch` has no recorded remote default to read, and git-pair refuses rather
than guess what has landed. `GIT_PAIR_DEFAULT_BRANCH` carries the same ref for a whole job, the flag
outranks it, and a destination taken from the environment is named on stderr and reported as
`default_branch_source: "env"`.

Full flags, span semantics and the JSON shapes: [references/cli.md](references/cli.md). The landing
side, which you read about and do not run: [references/integration.md](references/integration.md). The
repository's own scripts at a lifecycle point, and the consent commands and flags that are a person's to
answer and never an agent's: [references/hooks.md](references/hooks.md).
Putting this skill into a repository or a machine: [references/installing-the-skill.md](references/installing-the-skill.md).

## ABOUT.md

`ABOUT.md` is the canonical description of the change, and the reviewer reads it first. Fill it in
before handing off, and keep it current through the loop — it is the one place your reasoning is
reviewable:

- purpose of the change,
- what changed,
- design decisions and why,
- validation performed,
- known limitations and open questions.

`init` scaffolds those sections. A repository may commit `.git-pair/about-template.md` and choose its
own, so fill in whatever headings `ABOUT.md` actually has rather than the list above — an `ABOUT.md`
still holding its scaffold is the most common cause of a confused reviewer, and `change ready` says so
on stderr.

Answer reviewers in `DISCUSSION.md` under `changesets/<id>/`, or in a mirrored discussion under
`changesets/<id>/discussion/` (`discussion/<path>.md` for a file, `discussion/<dir>/DISCUSSION.md`
for a directory) when the conversation is targeted to one path. Both are plain Markdown written by
both sides, with no schema — your own headings, your own level, your own shape of reply — and
nothing parses them. A reply is an appended section, and it names who is answering — `### Response`
under the reviewer's heading is enough — because the two voices sit in one file, and git history,
which does record who wrote each line and in what order, is not what a reader of the file sees.
Initialize any of these files from its template with `git pair change discussion [path]` when it
does not exist yet: none are scaffolded by `git pair init`, because empty conversation files in
every changeset are bloat. A team that wants a shape for the conversation commits
`.git-pair/discussion-template.md` (or `.git-pair/file-discussion-template.md` for mirrored
discussions, where `{{path}}` names the target), read by the same rules as
`.git-pair/about-template.md`. `ABOUT.md` may be commented on by the reviewer, but it is not where a
conversation happens: it describes the change.

## Reading a review that just arrived

Use `git pair change feedback`. Do not use `git pair diff --unreviewed` for it: immediately after a
submission that span is empty, because the submission _is_ the newest commit. `--unreviewed` is the
reviewer's question ("what has landed since I reviewed"); `change feedback` is the author's ("what did
the reviewer just tell me").

Treat everything the submission introduced as intentional feedback — including direct code edits,
comments in source, `ABOUT.md` edits, and whatever the reviewer wrote in `DISCUSSION.md`.

### Surviving review additions

`change ready` refuses when a non-blank line added by the most recent review submission still survives
unchanged at `HEAD`. That check exists because a reviewer's edit is a request, not a suggestion.

Open every `path:line` it reports and address, respond to, remove, or consciously retain each one. Only
then run `git pair change ready --allow-surviving-review-additions`. The override states that you
verified the surviving lines; it is not a way past a check you have not read.

### Reviewer text in ABOUT.md

`ABOUT.md` is your account of the change, so a reviewer's sentence left inside it blocks the hand-off the
same way a comment in your source does. Keep the description you want: remove their lines, or rewrite the
point as your own text — the check compares lines exactly, so a rewrite reads as yours. Acknowledge rather
than rewrite only when you meant to keep their wording. Answer the point in `DISCUSSION.md`; do not settle it by
leaving their text standing in your description.

### Reviewer text in an implementation file

A comment a reviewer left in a file outside `changesets/<id>/` is a request written into your source. It is
not an annotation to keep. Once you have done the work it asks for, delete the reviewer's line in the same
commit. A line you deleted no longer survives, so the check stops reporting it — that is the resolution the
check aims at, not a way around it. Do not answer in place: a `// done` reply leaves reviewer text in the
file and is a worse answer than the one in `DISCUSSION.md`.

Do not transcribe the comment before deleting it. The review commit introduced the line and your fix commit
removes it, so git history already records that the feedback existed and what became of it. Record the
substance only when it needs further discussion, elaboration, or another person:

- settled and nothing to add → delete it and move on;
- needs discussion, elaboration or collaboration → find an existing related heading in `DISCUSSION.md`, or
  create a new one, and write your reply under it. Quote the reviewer's line only when its exact wording is what
  is in question; otherwise the point in your own words is enough, and the review commit already holds their
  text. `ABOUT.md` is not home for it: it describes the change, and a conversation is not a description of it.
- the reviewer's line is code you are keeping → leave it in place and acknowledge it with
  `--allow-surviving-review-additions`.

## Exit codes

| Code | Meaning                                                                                                                                                                                                                                                                                           | What to do                                      |
| ---- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------- |
| 0    | success                                                                                                                                                                                                                                                                                           | —                                               |
| 1    | the invocation was right and the repository said no: surviving additions, dirty tree, missing `ABOUT.md`, `check` printing `NOT READY:`, `change integrate` refusing work the gate would refuse or a child whose parent has not landed, `change wait` timing out or finding a `WORKING` changeset | fix the state, retry                            |
| 2    | usage error: unknown flag or subcommand, detached HEAD, no changeset for this branch, ambiguous changeset, TUI or editor command without a terminal                                                                                                                                               | fix the command; retrying unchanged fails again |
| 3    | git itself failed: not a repository, a git subprocess failed                                                                                                                                                                                                                                      | fix the repository                              |

The split between 1 and 2 is load-bearing for agents: 1 means the repository changed under you, 2 means
your command was wrong.

`check` and `--json` interact in one way worth remembering: the human form puts the verdict in the exit
code, and the JSON form exits 0 either way and puts it in `ready`. So a JSON gate asks `jq`:

```bash
git pair check --json | jq -e '.ready'

# and the gate for an automatic merge, which is the same command's other half:
git pair check --json | jq -e '.ready and .integrating'
```

## JSON

Every array is `[]` for "asked, and none", never null — so branch on a field, not on the presence of a
key. Two fields answer null on purpose: `latest_review` is an object that does not exist before the
first review, and `uncommitted` reports that the question belongs to a checkout the command does not
stand in. `git pair change feedback` and `git pair diff` have no JSON at all; they print the report
itself, and `--json` says so on stderr.

## States

`WORKING`, `READY`, `BLOCKED`, `FEEDBACK`, `APPROVED`, `INTEGRATING`. There is no state for a landed
changeset: landing is ordinary git, and `landed`, `landed_commit` and `landed_branch` are reported beside the
state rather than as another value of it.

- `READY` — offered for review; `change wait` has something to wait for.
- `BLOCKED` — a `--block` review must be answered before the work can go forward.
- `FEEDBACK` — a `--feedback` review arrived. It permits integration, which is a policy of the
  repository, not a permission to skip the work.
- `APPROVED` — stop the review loop and follow the surrounding integration workflow. Run `git pair check`
  when asked whether it may land.
- `INTEGRATING` — the author has asked for this head to be merged (`change integrate`). It is a state
  because it is a marker, and it is **not** a verdict: the approval underneath is what permits the merge,
  so `check` reports `ready` and `integrating` separately and CI gates on both.
- Abandoned is a terminal marker, not a state; `status` reports it as such.

## What is not yours

Landing is three steps, and you take part in the first two:

1. `git pair check` — the gate, run by the author, the destination owner or by CI alike.
2. `git pair change integrate` — the author's request that this head be merged, as one marker commit. Push it:
   the declaration is a commit, and pushing it is what lets the owner or their job read it.
3. The merge, with ordinary git, by whoever owns the destination branch — a person, or a job they wrote. Once
   the destination carries `changesets/<id>/`, the changeset is landed.

Asked to land a change, you declare it: `check`, `change integrate`, push, then report what is waiting. The
merge becomes yours only where the repository's own workflow says it is; a session instruction does not make it
yours, and `git pair change integrate` is never the merge.

The repository may also declare which of those steps the advice's answer is: `.git-pair/config` states a
landing route, and the sentence `check`, `status`, `change wait` and `review submit` print follows it. Under
`automated` the sentence names the declaration and the push, and the merge is offered nowhere — the
repository saying the merge is a job's. Under `custom` it names the step the repository wrote, such as
opening a pull request. Read the sentence the tool prints rather than a remembered one, and let
`landing_route` in `--json` tell you which route you are standing in.

A stacked child cannot be landed until its parent has been landed. `change integrate` will refuse to
declare the child. A passing `check` on a child is not permission to merge the child. Work to land the bottom of
the stack first.

Rebasing after an approval invalidates it: a review names the commits it looked at, and rebasing rewrites
those. Merging the destination in does not — it rewrites nothing, and content the destination already carries is
credited rather than counted as unreviewed work. A review stays valid while:

- the commit the approval's `Review-Head` names is still an ancestor of `HEAD`
- nothing outside `changesets/<this-changeset-slug>/` has changed since the newest marker, except content the
  destination already carries

Merging an unlanded parent in is not credited, because the destination does not carry it yet: that is the stack
rule above, not a way around it.

Never edit a review marker's `Review-Head` to make the comparison line
up — that trailer is the reviewer's statement about what they looked at, not yours to amend.

`git pair status` and `git pair queue` also report a finding that is somebody's unfinished housekeeping and
not your change's state: `LANDED UNREVIEWED`, a changeset whose directory is in the destination while the
destination holds no approval of what it carries: no approval at all, a squash that brought no markers, or an
approval naming commits the landing left behind. Read it with `git pair status --changeset <id>`. No
command closes it — there is nothing to write — so report it and leave it. One thing ends the report, and it is
a commit rather than a command: once a `git pair change tidy` reaches the destination, the directory sits under
`changesets/.landed/` and the changeset is out of the heading, because a reviewed commit has filed the record
away. The finding is not thereby false — `status --changeset <id>` still reads the chain and still says
`reviewed: false` — and a tidy nobody has merged silences nothing.

## Mistakes that cost a review cycle

- Asking the user to review without running `git pair change ready`.
- Reading a fresh review with `git pair diff --unreviewed`, getting an empty diff, and concluding the
  reviewer said nothing.
- Running `review submit --approve` because it is the command that changes the state you want.
- Retrying an exit-2 refusal unchanged. Exit 2 says the command was wrong, not the repository.
- Treating `git pair status` output as permission to merge. `status` observes; `check` decides.
- Running `git pair change integrate` instead of `git pair check`, or before it. The declaration refuses
  what the gate refuses, and it licenses nothing on its own.
- Leaving an answered reviewer comment in a source file. Delete it once the work is done; history keeps it.
- Leaving a changeset `READY` when the work is not finished: run `git pair change unready` first.
- Assuming `git pair check --json` failing looks like a non-zero exit. It exits 0 and says `false`.
