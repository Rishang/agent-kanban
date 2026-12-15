# Revising a plan

Read this before the first revision of a plan (version 2 onward).

## Changelog (required from version 2)

The board keeps only the latest plan text, so this section is the plan's only record of how it evolved.

- A `## Changelog` section just before the Deviation log, one line per version, newest first, with the date: `- **v3** (YYYY-MM-DD): what changed and why.` Version 2 also adds the `- **v1**` line.
- Every new version gets a line: your revisions, a recorded decision (`decided=`), a deviation row (the line can just say "deviation log: S3").
- A version you didn't write (a human edited the plan on the board, or the repo file changed) gets a line on your next revision: compare `get_plan` with your file and write `- **v4** (date): edited on the board: <what changed>`. If you can't tell what changed, say so.
- Append only; never rewrite or drop earlier lines. An HTML plan keeps the same list in its page.

## TL;DR (every version)

Rewrite the `## TL;DR` above the Changelog so it describes the plan as it stands now: what gets built, each decision as decided, the main risk, what's out of scope. No history there; that's the Changelog's job. A recorded decision (`decided=`) updates its bullet in the same version.

## Comments on passages

If `get_plan` ends with "Open comments on passages of this plan", reviewers selected text in the plan and commented on it; each is listed as `#41 [section] "quoted text", who: comment`, with replies. Address each in the revision, then answer it with `add_comment id reply_to=41` saying what changed (or why you didn't change it). Only a human resolves them; a comment "made on v2" whose quote is no longer in the plan was probably already handled by a rewrite, so say so in your reply.

## What changed

After a revision, put a `<Callout kind="changed" title="What changed since version N:">` under the stats. It covers only the latest revision, so replace the previous one.
