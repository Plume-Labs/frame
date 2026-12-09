# Work loop

Read at each iteration of `/loop` without a prompt. One turn does the following, in order.

## 0. Check usage
- Call `get_claude_usage` (usage MCP) and read the session and weekly percentages in `raw_text`.
- 95% or more (session or week): stop, start nothing.
- 80% or more: finish what is under way, start nothing new.
- 60% or more: slow down (one short job only, targeted reviews).
- MCP failure: treat as 80%.
- At 80% or more, skip to d and ask for a long delay (20 to 30 min).

## a. Look around
- `git fetch origin`; state of the current branch against `origin/main`.
- `gh pr list` and `gh pr checks <n>` for each open pull request. A red check on one of our
  branches comes before any new work: fix it, or report it as blocked.

## b. Pick one job
- One job at a time. Source: the job the owner named in the session, or the open pull request
  of the current branch; nothing else (this repository has no label that queues work for Claude).
- No job named: skip to d.

## c. Do it
1. Branch `claude/<topic>` cut from `origin/main`, in a throwaway worktree.
2. Brief `codeur` (Sonnet) with the goal, the files in scope, what is ruled out. Tests green
   (see `CLAUDE.md`), commits signed off.
3. Fresh `relecteur` (Opus) on the whole branch. One correction round at most; if it still
   returns BLOQUANT, mark the job "blocked", say why, and stop on it.
4. Push the branch and open a pull request (not a draft, short body). The owner merges.

## d. Nothing to do
Do not loop on empty: report in one line and wait a long delay (20 to 30 minutes).

## Forbidden
- Pushing to `main`, merging a pull request.
- Deploying, or any write to a cluster.
- `git add -A` or `git add .`.
- Any secret or site-specific value in the repository (it is public).
- Deciding a trade-off alone: ask the owner.
