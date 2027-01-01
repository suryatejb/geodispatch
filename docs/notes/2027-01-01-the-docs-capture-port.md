## 2027-01-01: the docs-capture tool, ported for terminal captures

An AI tool wrote this change and these notes, and ran every check below; I have not
reviewed them. The outline's capture rules ask for GeoPulse's docs-capture tool: terminal
output rendered as images, redacted first, with a leak check before anything is saved.
This change brings over its terminal half, for the Phase 1 visuals' terminal output.

### What came over, and what did not

- From GeoPulse's `tools/docs-capture` (at its commit 2bdbe4c, unchanged apart from what
  follows): `capture_cmd.py`, `render.py`, `redaction.py`, `check_files.py` and
  `selftest.py`, with its README and requirements.
- Not ported: `capture_web.py` (browser, JSON, Grafana and Airflow captures), `make_gif.py`
  and the offline test pages. No GeoDispatch visual needs them yet; the phases that show
  a web page or a GIF will bring them over.
- Renamed for this repository: the default raw-output folder
  (`%LOCALAPPDATA%\geodispatch-docs-capture\raw`), the Terraform state bucket the account
  ID is read from (`geodispatch-tfstate-<id>`, once Phase 8 creates it), and the examples.
- Moved: the local Terraform files the tool reads my account ID, my IP and my budget email
  from. GeoPulse kept Terraform under `infra/terraform/aws`; the outline puts it under
  `deploy/`, so the tool now looks in `deploy/terraform`. Those files do not exist yet, so
  the paths are placeholders until Phase 8 lays Terraform out. Until then only the
  generic rules apply: a 12-digit number or a public address refuses a capture instead of
  being redacted.
- Added: Linux and WSL user paths are redacted and flagged, whatever the name: a home
  folder under `/home`, the Windows users folder seen from WSL or Git Bash, and WSL home
  folders as Windows shows them (`\\wsl.localhost\...` and the like) and as VS Code's WSL
  URIs do. GeoPulse redacted only Windows user paths, but this repository's runs are in
  WSL, where the user name can differ from the Windows one. For the same reason a new
  variable, `DOCS_CAPTURE_USERNAMES`, adds user names the environment does not give: run
  from PowerShell, the tool knows only the Windows name, so a bare WSL name (in `ls -l`,
  `whoami` or a prompt) is neither redacted nor refused unless it is set. A password in a
  URL with no user name before it is now redacted and flagged too, and IDs next to an
  underscore are found.

### The self-test

- **Kept:** every redaction and leak rule check of the GeoPulse self-test, the refused and
  allowed commands, and the PowerShell CLIXML checks. Two of them sat among the Grafana
  checks and test `redaction.py` itself, so they are kept as checks of their own: 13-digit
  epoch milliseconds (as in a dashboard URL) are not flagged as an account ID, and a
  private node address is not flagged. The first was dropped by mistake in the first
  draft, and the review found it.
- **Kept, in a new form:** the terminal capture from a saved file, with a fake ALB
  hostname in the title, the shown command and the output. Every written file must have
  it replaced.
- **Dropped:** the web, JSON, Grafana and Airflow checks, which test `capture_web.py`.
- **New:**
  - a capture with a value no rule can redact (an unknown 12-digit number) must be
    refused and write nothing;
  - addresses in each of the three IPv4 documentation ranges are kept and not flagged;
  - a Windows user path with a name that is not among the private values, a Linux home
    path, the Windows users folder seen from WSL and from Git Bash, a WSL home folder as
    Windows and VS Code show it, and a URL password with an empty user are each redacted,
    and flagged before redaction;
  - the names in `DOCS_CAPTURE_USERNAMES` are read into the user names;
  - an IAM ID and a resource ID between underscores are redacted.
- **The made-up values are built at run time.** My answer of 2027-01-01 asked for this for
  the 12-digit ID and the user path, and for addresses from the documentation ranges.
  "Your IP" and the node host names are documentation addresses. The AI tool built the
  other made-up values that the leak scan or the secret scan refuses in the same way; see
  "An open question for me" below. For the same reason, `redaction.py` builds the start
  of its ARN pattern at run time. No allowlist was widened for this. Building a value
  from pieces hides it from both scans whether it is made up or real, so each such value
  is defined in one block at the top of `selftest.py`, where a reader can see it is made
  up.

### An open question for me

My answer approved two things for the self-test: addresses from the documentation ranges,
and building its 12-digit ID and its user path at run time. The AI tool went further,
on its own decision. These values are built at run time too:
- the email address, the ARN, the AWS resource IDs, the IAM ID, the passwords in the
  URLs, and an image tag that gitleaks read as a key (the tag is not private: the
  self-test keeps it);
- two addresses outside the documentation ranges: a public one, for the rule that takes
  public addresses out, and a private one (`10.x`), for the rule that keeps private
  addresses. No documentation address is public, so the first check needs its address.
  The second goes through the same code path as the documentation addresses, but it also
  catches a rule that took out every address outside the documentation ranges, which the
  documentation addresses cannot.

For each, the choices are to keep the value built at run time, or to drop the check that
uses it (which weakens that check). The AI tool did not wait for my answer: my rules let
it decide what is not on the list of things it must not decide alone, record why, and
carry on, and dropping a check is on that list. If I choose otherwise, a later change
undoes it.
- The self-test passes on the commit that merges on Windows with Python 3.11, with Pillow
  13.0.0 installed with `--require-hashes`, and on Linux (WSL) with Python 3.12. There the
  same Linux wheel CI installs was unpacked by hand, since WSL's Python has no pip; CI is
  the first pip install on Linux.

### The leak scan, and the proof that it still catches real values

The leak scan that runs on every commit is local, outside the repository. As I approved
on 2027-01-01, it now allows the IPv4 documentation ranges 192.0.2.0/24,
198.51.100.0/24 and 203.0.113.0/24, as it already allowed 2001:db8::/32. Such an address
is allowed only standing alone; one run into a longer dotted string is still caught.
Its tests cover an allowed address in each range and 12 real-looking ones that are still
caught. To show that the scans still catch each kind of value when it is real, the AI tool
wrote every value the self-test builds out whole, in a throwaway folder, and ran both
scans on it:
- The two earlier runs found three kinds the leak scan missed: a user path written with
  forward slashes, a password in a URL, and an AWS IAM unique ID. The AI tool added a
  rule for each. A redacted `<user>:<password>@` is not caught.
- Those runs put several values on one line, so a line's hit did not show that each
  value on it was caught; the review found that four kinds of resource ID (instances,
  launch templates, Elastic IPs, NAT gateways) were not. The leak scan now catches every
  resource ID prefix the tool redacts, and a URL password with an empty user or beside a
  placeholder user. A quote mark still ends a URL's user or password, so that a match
  never runs across two quoted strings: a password with a quote mark in it is not caught.
- The last run puts one value on each line: 28 values. The leak scan caught 26. It
  missed the Linux home path with the self-test's made-up name (it has no rule for any
  name under `/home`). With my real user name the path is caught: that run was on
  Windows, so the name was my Windows user name, and my WSL user name on this laptop is
  the same name, caught by the same rule. It also missed the image tag
  alone, which is not private. gitleaks, which runs in CI, caught none of the 28 on their
  own; the leak scan is the one that covers them.
- The leak scan's 31 tests pass, and 39 of its 39 planted faults are caught.

### Pillow, and the CI job

- `requirements.txt` pins Pillow 13.0.0 by PyPI's hashes, and the install uses
  `--require-hashes`. The hashes cover the CPython 3.12 Linux wheel (CI) and the
  CPython 3.11, 3.12 and 3.13 Windows wheels. Each of the four matches the SHA-256 that
  PyPI publishes for that file.
- A new CI job, "Docs capture self-test", installs Pillow that way and runs the self-test.
  It then runs `check_files.py` over `docs/` and `README.md`; today neither has a private
  value in it.
- That step runs without the user and computer name variables. The tool treats those
  names as private, and on CI's first run they were the runner's: the user name
  "runner", a word on 65 lines of the docs, failed the step. The runner's names are not
  private, and mine are known only to a local run, which still checks them. Every pattern
  still runs in CI. The AI tool reproduced the failure in WSL with `USER=runner`, and
  showed that the step passes with the variables removed.
- Before the first commit, the AI tool ran the repository's pinned gitleaks and
  actionlint on the files; both were clean. gitleaks scans every commit in CI, so a
  made-up secret must never be committed, even once.

### The known-bad inputs

Each will be planted alone in a clean copy, committed, and run three times, on the
commit that merges; each run must fail with the message named for it:
- ARNs not redacted; a public address kept; every address redacted (so the documentation
  ranges and private addresses would be too);
- emails not redacted; node hostnames kept; unknown 12-digit numbers not flagged, and
  13-digit ones flagged;
- `printenv` allowed; CLIXML not flagged;
- a capture written despite a leak; a title not redacted (the failure must name the
  hostname rule);
- Windows, Linux and WSL user paths kept, and not flagged (WSL home folders as Windows and
  VS Code show them included); URL passwords kept, and those with an empty user;
  `DOCS_CAPTURE_USERNAMES` not read; IDs next to an underscore not found;
- a public address planted in `docs/results.md`, which `check_files.py` must catch, run
  as the CI step runs it.

### Not in this change

The terminal half of the failover visual, captured with this tool, comes next, in its
own pull request.
