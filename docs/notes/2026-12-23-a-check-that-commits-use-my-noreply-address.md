## 2026-12-23: a check that commits use my noreply address

One commit on main (d5a3f53, a merge) was made with a private address instead of my
GitHub noreply address. I'll deal with that commit myself; history is not rewritten
here. This check finds a wrong address in a pull request or a push and turns CI red; it
can't stop one. An AI tool wrote it, and I have not reviewed it.

### How it works

`tools/commitemails` reads the commits CI is checking and fails if one has an author or
committer address other than my noreply address. It runs in the security job, which
already fetches the whole history.

- **Which commits.** A pull request is checked for every commit of its head that its
  base branch, as CI fetched it, doesn't have. The base commit GitHub recorded with the
  event can be older, and then main's own later commits would count as the pull
  request's. A push to main is checked for the pushed commits (before..after). A push
  to a `phase0/**` branch, the only other branches push CI runs on, is checked for
  every commit main doesn't have, which also covers a new branch and a force-push. Any
  other branch is checked only once a pull request is open for it. The weekly run and a manual run on main check main's
  tip; a manual run on another branch checks what main doesn't have. So d5a3f53, which
  is already on main, fails no run; a scan of the whole history would have failed every
  run until that commit was gone. Any other event is refused, so a trigger added later
  can't pass by checking the wrong commits.
- **GitHub's merges.** When a pull request is merged with a merge commit, GitHub makes
  the commit and records its own noreply address as the committer. Those commits
  are accepted only if they are merges of exactly two commits and their author is my
  address. A plain commit with GitHub as its committer is refused. Anyone could write
  that committer address on a merge they make locally; that leaks nothing, so I accept
  it.
- **What it can't do.** A red pull request blocks a merge only if the check is
  required, and GitHub's merge commit is first checked after it is on main. GitHub's
  author address on that commit comes from my account's email settings. So my account
  keeps "Keep my email addresses private" and "Block command line pushes that expose my
  email" on, and the check is what catches a mistake that gets past them. A branch
  pushed without a pull request (other than `phase0/**`) is never checked: my flow
  pushes a branch before opening its pull request, so that first push is checked only
  when the pull request opens. If I rewrite main to remove d5a3f53, the push that does
  it usually fails the check with status 2, because the commit main pointed to before
  is gone and its range can't be read; if another branch still holds that commit, the
  rewritten commits are checked instead. Either way it fails closed, and the run after
  it passes.
- **Exact comparison.** Addresses are compared ignoring the case of ASCII letters only.
  Unicode case folding would let a look-alike (a long s for an s) pass. The addresses
  are read with git's `%ae` and `%ce`, which a `.mailmap` never changes (only `%aE` and
  `%cE` follow it), so a `.mailmap` in a pull request can't rename an address;
  `--no-use-mailmap` only makes that explicit. `-want` must be shaped like a noreply
  address: digits, a plus, a name, then the domain.
  Every commit ID must be a full ID, and the base branch a plain name, so that git can
  never read a value as an option. Replace refs are ignored, so a replacement can't
  stand in for a commit (CI doesn't fetch them, so this is for local runs).
- **It checks itself.** CI runs the tool and the workflow from the commit it checks, so
  a change that broke them would be checked by the broken version. The check guards
  against mistakes, not against someone who can push.
- **No address in the repo or the log.** My address contains my account name, so it is
  not written in the repo: CI builds it from GitHub's context (`repository_owner_id` and
  `repository_owner`). The tool never prints an address it refuses, because CI logs are
  public. It names the commit and says which address is wrong.
- **It fails closed.** A missing argument, an unreadable commit or a git error is exit
  status 2, never a pass.

### How it is checked

The tests build throwaway repositories with planted commits made with another address,
as the author and as the committer. They check every event, a planted commit deep in a
range, GitHub's merges, a new branch, bad arguments, and that the refused address is not
printed. Each rule has a planted fault in the tool; the runs are saved in the evidence
directory for 2026-12-23 (`proofs-emails*`, the last on this pull request's final
commit). The tool was also run on this repository's real history, built from this pull
request's last code change, and saved in `emails-real-history-2`: as pushes to main,
bddbf6a..dd50776 and a7bd366..dd50776 (both hold d5a3f53) are refused, and
dd50776..787d495, the 54 commits since with GitHub's merges among them, is accepted; so
is a weekly run on 787d495. The output holds no address. Turning off signature output has no planted fault: it
only matters with a signing key in the user's git config.

