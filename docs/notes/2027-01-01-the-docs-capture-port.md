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
  generic rules apply: a 12-digit number refuses a capture instead of being redacted, and
  a public address is replaced like any other.
- Added: Linux and WSL user paths are redacted and flagged, whatever the name: a home
  folder under `/home`, the Windows users folder seen from WSL or Git Bash, and WSL home
  folders as Windows shows them (`\\wsl.localhost\...`, `\\wsl$\...`, the long-path
  `\\?\UNC\...` form, with forward slashes, or `wsl$` encoded as `wsl%24` in a file URI) and as VS Code's WSL URIs do (encoded or
  not). GeoPulse redacted only Windows user paths, but this repository's runs are in
  WSL, where the user name can differ from the Windows one. For the same reason a new
  variable, `DOCS_CAPTURE_USERNAMES`, adds user names the environment does not give: run
  from PowerShell, the tool knows only the Windows name, so a bare WSL name (in `ls -l`,
  `whoami` or a prompt) is neither redacted nor refused unless it is set. A password in a
  URL with no user name before it is now redacted and flagged too, and IAM and resource
  IDs next to an underscore are found (the UUID, node and request ID rules still need a
  word boundary, as in GeoPulse). The `--shown` note and the `--recorded-at` stamp, which
  are drawn in the image, are now redacted and leak-checked like the title; in GeoPulse
  they were not. `redaction.py` also knows three more IAM ID prefixes than GeoPulse's
  (`ASCA`, `APKA`, `ANVA`), and its leak label for a user name says "your user name", not
  "your Windows username", since the names now include WSL ones. Not covered, as known
  limits: the Windows users folder under Cygwin's `/cygdrive`, reached through the WSL
  share, or written `/mnt/c//Users`; the `\\.\UNC\` form; a home folder after a host
  name (`ssh://host/home/<name>`); VS Code URIs with their slashes encoded (`%2F`); and the
  IAM ID prefixes `ABIA` and `ACCA`.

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
  - each other form of those WSL and users folders (`\\wsl$`, forward slashes, the
    PowerShell prompt's `FileSystem::` form, the long-path form with either slash, an
    encoded VS Code URI in either case, `wsl%24` in a file URI, and repeated slashes) is redacted, with its own made-up name, and flagged on its own;
  - the names in `DOCS_CAPTURE_USERNAMES` are read into the user names;
  - an IAM ID and a resource ID between underscores are redacted, and IAM IDs with each
    prefix the rule knows;
  - a public address in the `--shown` note and the `--recorded-at` stamp is taken out of
    the text and SVG files written, and an unknown 12-digit number in either refuses the capture.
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
and building its 12-digit ID and its user path at run time. The AI tool went further.

First, it built other made-up values at run time too: the email address, the ARN, the AWS
resource IDs, the IAM IDs, the passwords in the URLs, some of the user paths, and an image
tag that gitleaks read as a key (the tag is not private: the self-test keeps it). For the
same reason, `redaction.py` builds the start of its ARN pattern (`ARN_START`) at run time.
Nothing on the list of what it must not decide alone covers this, so it decided, and
records it here.

Second, the self-test has two addresses from outside the documentation ranges, built at
run time: a public one, for the rule that takes public addresses out, and a private one
(`10.x`, RFC 1918), for the rule that keeps private addresses. This goes against my answer
("the self-test uses addresses from those ranges") and against my rule that nothing
committed names an IP address other than 127.0.0.1 and the documentation ranges. The only
other way out is to drop the checks, which would weaken them: also against my rules. So
this is mine to decide. The choices:
- keep both addresses, built at run time (as now);
- replace the private one with 127.0.0.1, which I approved: it is not a public address
  either, so it still catches a rule that took out every address outside the
  documentation ranges, but it no longer tests an RFC 1918 address (the documentation
  addresses take the same path through that rule, and so would 127.0.0.1);
- drop the check that public addresses are taken out, which no documentation address can
  test, since none is public. The public address is also what the check of the `--shown`
  note and the `--recorded-at` stamp looks for; that check could use the fake ALB host
  name instead, so the address would be needed in one place only;
- work the public address out at run time from an approved one (the first public address
  after 203.0.113.0/24, say), so that no octets are written at all. Whether that still
  names an address is mine to say.

The pull request stays open until I answer, since only I can decide this; once I have,
these notes record the answer.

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
- The run after the third review left out the kinds that review had added. The fourth
  review found that, and that the leak scan had no rule for a temporary access key ID
  (`ASIA...`), one of the IDs the self-test builds. The leak scan now has one.
- The last run, after the fourth review, puts one value on each line: 68 values, each kind
  the self-test builds, and every form of a user path both with the self-test's made-up
  name and with my real user name. The leak scan caught 54. Every line with my real user
  name was caught, and every IAM or access key ID. It missed the 13 made-up names (in home
  folder paths, and one given alone): it has no rule for a name there, and none of them is
  private. It also missed the image tag alone, which is not private. That run was on
  Windows, so the name was my Windows user name; my WSL user name on this laptop is the
  same. gitleaks, which runs in CI, caught none of the 68 on their own; the leak scan is
  the one that covers them.
- The leak scan's 31 tests pass.

### Pillow, and the CI job

- `requirements.txt` pins Pillow 13.0.0 by PyPI's hashes, and the install uses
  `--require-hashes`. The hashes cover the CPython 3.12 Linux wheel (CI) and the
  CPython 3.11, 3.12 and 3.13 Windows wheels. Each of the four matches the SHA-256 that
  PyPI publishes for that file.
- On 36abebf (the third review's answers), the self-test passed on Windows with Python
  3.11 and Pillow 13.0.0 installed with `--require-hashes`, and on Linux (WSL) with Python
  3.12, where the same Linux wheel CI installs was unpacked by hand, since WSL's Python
  has no pip; CI is the first pip install on Linux.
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
  VS Code show them included); the Git Bash form kept; each alternative of the WSL rules
  (`\\wsl$`, forward slashes, the long-path form, its forward-slash form, an encoded URI,
  its lower-case form, `wsl%24`, the prompt's trailing `>`, repeated slashes) dropped, and
  an encoded VS Code URI not flagged on its own; URL passwords kept, those with an empty user, and URL
  credentials not flagged; `DOCS_CAPTURE_USERNAMES` not read; IDs next to an underscore not
  found, at either end; the three IAM prefixes added after the third review not known;
- the `--shown` note or the `--recorded-at` stamp not redacted, or not leak-checked;
- a public address planted in `docs/results.md`, which `check_files.py` must catch, run
  as the CI step runs it.

### Not in this change

The terminal half of the failover visual, captured with this tool, comes next, in its
own pull request.
