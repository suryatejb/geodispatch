# docs-capture

Makes the terminal images in `docs/` from real command output, with private values removed
first. It is the terminal half of GeoPulse's docs-capture tool, ported as the outline's
capture rules ask. The web, Grafana, Airflow and GIF parts are not ported yet; later
phases will add them when their visuals need them. Nothing here is part of the GeoDispatch
service.

| Script | What it does |
|---|---|
| `capture_cmd.py` | Runs a PowerShell command (or takes saved output), redacts it, and renders a terminal-style PNG + SVG + `.txt`. |
| `check_files.py` | Runs the leak check over files or folders, e.g. `docs/`. |
| `selftest.py` | Tests the redaction rules and a terminal capture with made-up values. CI runs it. |
| `redaction.py`, `render.py` | Shared redaction rules and terminal renderer. |

## Rules the tools enforce

- **Redaction happens before rendering.** The tools replace these with placeholders:
  - the account ID, IP addresses and emails;
  - ARNs, ALB and other `amazonaws.com` hostnames, and ECR registry hosts;
  - resource IDs (`vpc-`, `vol-`, `i-`, …) and node hostnames (`<node-1>`, stable per node);
  - UUIDs, request IDs and IAM IDs;
  - credentials in URLs (a password with no user name too);
  - user paths: a Windows user's folder, Linux and WSL home folders (under `/home`), the
    Windows users folder seen from WSL or Git Bash, and WSL home folders as Windows
    (`\\wsl.localhost\`, `\\wsl$\`, `\\?\UNC\wsl...`, with forward slashes, or `wsl%24` in a file URI) and VS Code
    (`wsl+<distro>`, or `wsl%2B<distro>` in an encoded URI) show them. A placeholder is exactly
    `<user>`: any other name is taken out, `runner` or `ubuntu` included. A password in a URL
    written as a template (`${...}`) is replaced in a capture like any other, and refused by
    `check_files.py`; that errs on the side of refusing.
  - Not covered (known limits): the Windows users folder under Cygwin's `/cygdrive/<drive>`,
    reached through the WSL share (`\\wsl.localhost\<distro>\mnt\<drive>\...`), or written
    `/mnt/<drive>//Users`; the `\\.\UNC\` form; a home folder after a host name
    (`ssh://host/home/...`); VS Code URIs with encoded slashes (`%2F`); the IAM ID
    prefixes `ABIA` and `ACCA`.

  Private addresses (such as `10.x`) and the IPv4 documentation ranges are kept.
- **Leak check after redaction.** If anything private-looking remains (including any
  unknown 12-digit number), the tool exits with an error and writes nothing.
- **Refused commands.** Anything that could print a secret:
  - `kubectl get/describe secret` and `printenv`;
  - `terraform show` / `state pull`, and a bare `terraform output -json`;
  - password variables and `get-login-password`.
- **Raw output stays outside the repository**, in `DOCS_CAPTURE_RAW_DIR` (default
  `%LOCALAPPDATA%\geodispatch-docs-capture\raw`). The tool refuses a folder inside the repo.
- **No silent editing.** `--tail`, `--head` and `--grep` add a plain-English note to the image,
  for example `[showing only the final summary line (1 of 219)]`. `--grep` requires
  `--shown` for that description.
- **Titles, notes and stamps are redacted and checked too.** For example, an ALB address
  becomes `<alb-dns-name>` in the title bar; the `--shown` note and the `--recorded-at`
  stamp, which are drawn too, go through the same redaction and leak check.
- **Private values are read at run time, never stored here.** They come from git-ignored
  files under `deploy/terraform` (`backend.hcl`, `terraform.tfvars`,
  `bootstrap/terraform.tfvars`), from `git config user.email`, and from the user and
  computer names in the environment. The Terraform paths are placeholders: no such files
  exist until Phase 8, whose layout may name them differently (update `redaction.py`
  then). Until then the account ID, your IP and the budget email are not known to the
  tool, and only its generic rules apply: a 12-digit number refuses the capture instead of
  being redacted, and a public address is replaced like any other. More can be given with `DOCS_CAPTURE_ACCOUNT_IDS`,
  `DOCS_CAPTURE_IPS`, `DOCS_CAPTURE_EMAILS` and `DOCS_CAPTURE_USERNAMES`.
- **Capturing WSL output from PowerShell:** the environment gives only the Windows user
  name. If the WSL user name differs, set `DOCS_CAPTURE_USERNAMES` to it, or a bare WSL
  name (in `ls -l`, `whoami`, a bash prompt) is neither redacted nor refused.
- **Made-up private-looking values are built at run time.** The self-test never writes
  out whole a value that the repository's leak scan or secret scan refuses, so those scans
  keep refusing real ones. Its addresses come from the documentation ranges, except two:
  a public one, which the rule that takes public addresses out needs (no documentation
  address is public), and a private one (RFC 1918), for the rule that keeps private
  addresses. Whether to keep them is an open question for the owner (see the notes).

## Setup

```powershell
python -m venv tools\docs-capture\.venv          # git-ignored
tools\docs-capture\.venv\Scripts\python -m pip install --require-hashes -r tools\docs-capture\requirements.txt
tools\docs-capture\.venv\Scripts\python tools\docs-capture\selftest.py
```

`requirements.txt` pins Pillow by hash for CPython 3.11, 3.12 and 3.13 on 64-bit x86
Windows, and 3.12 on x86-64 Linux (CI). On another Python or an ARM machine the install
fails with `--require-hashes`; add that wheel's hash from PyPI first.

## Examples

```powershell
$py = 'tools\docs-capture\.venv\Scripts\python'

& $py tools\docs-capture\capture_cmd.py --name phase1-go-version --out-dir docs\img\phase1 `
    --title "The Go toolchain in WSL" --cmd "wsl.exe -d Ubuntu --exec go version"

& $py tools\docs-capture\capture_cmd.py --name phase1-failover --out-dir docs\img\phase1 `
    --title "Leader killed: the failover test's report" --from-file $env:LOCALAPPDATA\run.txt `
    --display-cmd "bash bench/failover.sh" --grep "writable again" --shown "the failover lines" `
    --recorded-at "2027-01-01 18:08 UTC"

& $py tools\docs-capture\check_files.py docs README.md
```
