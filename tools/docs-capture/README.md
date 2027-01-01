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
  - credentials in URLs, and Windows user paths.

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
- **Titles are redacted too.** For example, an ALB address becomes `<alb-dns-name>` in the
  title bar.
- **Private values are read at run time, never stored here.** They come from git-ignored
  files under `deploy/terraform` (`backend.hcl`, `terraform.tfvars`,
  `bootstrap/terraform.tfvars`), from `git config user.email`, and from the user and
  computer names in the environment. The Terraform paths are placeholders: no such files
  exist until Phase 8, whose layout may name them differently (update `redaction.py`
  then). Until then the account ID, your IP and the budget email are not known to the
  tool, and only its generic rules apply: a 12-digit number or a public address refuses
  the capture instead of being redacted. More can be given with `DOCS_CAPTURE_ACCOUNT_IDS`,
  `DOCS_CAPTURE_IPS` and `DOCS_CAPTURE_EMAILS`.
- **Made-up private-looking values are built at run time.** The self-test never writes
  one out whole, so the repository's leak scan and secret scan keep refusing real ones.
  Its addresses come from the documentation ranges, except a public and a private one
  that the rules under test need from outside them.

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
