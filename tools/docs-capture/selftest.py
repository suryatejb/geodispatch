"""Self-test for the redaction rules and the terminal capture, using only made-up values.

  python tools/docs-capture/selftest.py [--keep <folder for the test images>]

Every made-up value that looks private (an account ID, a user path, an email address, an
ARN, a resource ID, a key or password, an image tag, the two addresses below) is built at
run time from short pieces, so none of them appears whole in this file: the repository's
leak scan and secret scan would refuse the file, and they must keep refusing such values
when they are real. Addresses, node host names included, come from the documentation
ranges (192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24), except two from outside them. The
rule that takes public addresses out needs a public one, and no documentation address is
public. The rule that keeps private addresses is tested with a private (RFC 1918) one; the
documentation addresses take the same path through that rule, and 127.0.0.1 would too.
Whether to keep these two is a question for the owner (the notes, "An open question for me").
"""

from __future__ import annotations

import html
import os
import subprocess
import sys
import tempfile
from pathlib import Path

from redaction import PrivateValues, _Numberer, find_leaks, forbidden_reason, load_private_values, redact

HERE = Path(__file__).resolve().parent


def _cat(*parts: object) -> str:
    """Join pieces into one made-up value at run time."""
    return "".join(str(p) for p in parts)


def _dots(*octets: int) -> str:
    return ".".join(str(o) for o in octets)


def _one_line(stderr: str) -> str:
    """The end of a child's error output, on one line, so a failure names its reason."""
    return " | ".join(stderr.strip().splitlines())[-300:]


ACCOUNT = _cat("1111", "2222", "3333")          # a 12-digit account ID
OTHER_NUMBER = _cat("9876", "5432", "1098")     # another 12-digit number, in a temp path
UNKNOWN_ACCOUNT = _cat("4444", "5555", "6666")  # a 12-digit number not in the private values
MY_IP = "198.51.100.23"                         # documentation range: "your IP"
PUBLIC_IP = _dots(8, 8, 8, 8)                   # a public address: must become <public-ip>
PRIVATE_IP = _dots(10, 40, 7, 126)              # a private address: kept as it is
LINUX_USER = "wsluser"                          # a WSL user name that is not the Windows one
OTHER_USER = "otheruser"                        # a Windows user name not among the private values
WSL_WIN_USER = "otherwinuser"                   # the same, in the Windows users folder seen from WSL
WSL_USERS_DIR = _cat("/mnt/c", "/Users/")        # the Windows users folder seen from WSL
GITBASH_USERS_DIR = _cat("/c", "/Users/")        # the same from Git Bash or WSL's root mount
GITBASH_USER = "gitbashuser"
UNC_USER = "uncuser"                            # a WSL home folder as Windows shows it
REMOTE_USER = "remoteuser"                      # and as VS Code's WSL URI shows it
ENV_USERS = ("wslname1", "wslname2")            # names given in DOCS_CAPTURE_USERNAMES
# Each other form of a WSL home folder or a users folder, with its own made-up name, and
# the leak rule that must flag it on its own.
WSL_FORMS = [
    (_cat("\\\\wsl$", "\\Ubuntu\\home\\", "dollaruser", "\\work"), "dollaruser", "WSL home path seen from Windows"),
    ("//wsl.localhost/Ubuntu/home/fwduser/work", "fwduser", "WSL home path seen from Windows"),
    ("PS Microsoft.PowerShell.Core\\FileSystem::\\\\wsl.localhost\\Ubuntu\\home\\promptuser>", "promptuser",
     "WSL home path seen from Windows"),
    ("\\\\?\\UNC\\wsl.localhost\\Ubuntu\\home\\longpathuser\\work", "longpathuser", "WSL home path seen from Windows"),
    ("vscode-remote://wsl%2Bubuntu/home/encodeduser/geodispatch", "encodeduser", "WSL home path in a VS Code URI"),
    ("/home//dbluser/work", "dbluser", "Linux user path"),
    (_cat("/c", "/Users//", "dblwinuser", "/bin"), "dblwinuser", "WSL user path"),
    ("file://wsl%24/Ubuntu/home/pctuser/work", "pctuser", "WSL home path seen from Windows"),
    ("//?/UNC/wsl.localhost/Ubuntu/home/fwdlonguser/work", "fwdlonguser", "WSL home path seen from Windows"),
    ("vscode-remote://wsl%2bubuntu/home/lowencuser/geodispatch", "lowencuser", "WSL home path in a VS Code URI"),
]
# IAM unique IDs with each prefix the ID rule knows beyond AIDA (made up).
IAM_IDS = [_cat(p, "EXAMPLE", "EXAMPLE", "5678") for p in ("AROA", "AKIA", "ASIA", "ANPA", "AGPA", "AIPA", "ASCA", "APKA", "ANVA")]
WSL_FORM_LINES = "\n".join(form for form, _, _ in WSL_FORMS)
IAM_ID_LINE = " ".join(IAM_IDS)
EMAIL = _cat("someone", "@", "example", ".com")
USER = "testuser"
COMPUTER = "DESKTOP-TEST01"
USERS_DIR = _cat("C:", "\\", "Users", "\\")      # the Windows users folder
USERS_DIR_FWD = _cat("C:", "/", "Users", "/")
ARN_PREFIX = _cat("arn", ":", "aws")
IAM_ID = _cat("AIDA", "EXAMPLE", "EXAMPLE", "1234")
PASSWORD = _cat("s3cret", "passw0rd")
VPC = _cat("vpc", "-", "0a1b2c3d4e5f60718")
SUBNET = _cat("subnet", "-", "0123456789abcdef0")
SG = _cat("sg", "-", "00c77aacdbce1e6d1")
VOL = _cat("vol", "-", "0abb3b33c61c816e0")
INSTANCE = _cat("i", "-", "0123456789abcdef0")
ENI = _cat("eni", "-", "0123456789abcdef0")
LAUNCH_TEMPLATE = _cat("lt", "-", "092f1e9db0364c421")
EIP = _cat("eipalloc", "-", "0123456789abcdef0")
NAT = _cat("nat", "-", "0123456789abcdef0")
IMAGE_TAG = _cat("abc123", "def456")             # reads as a key to the secret scan
DB_URL = _cat("postgresql", "://", "geodispatch", ":", PASSWORD, "@geodispatch-db:5432/geodispatch")
REDIS_URL = _cat("redis", "://", ":", PASSWORD, "@cache:6379")  # a password with no user name

FAKE = PrivateValues(
    account_ids={ACCOUNT},
    ips={MY_IP},
    emails={EMAIL},
    usernames={USER},
    computer_names={COMPUTER},
)

SAMPLE = f"""\
{ARN_PREFIX}:iam::{ACCOUNT}:user/geodispatch-admin
image: {ACCOUNT}.dkr.ecr.us-east-1.amazonaws.com/geodispatch-api:{IMAGE_TAG}
http://k8s-geodispatch-geodispatch-0a1b2c3d4e-1234567890.us-east-1.elb.amazonaws.com/health
https://ABCDEF0123456789ABCDEF0123456789.gr7.us-east-1.eks.amazonaws.com
https://ec2.us-east-1.amazonaws.com
{VPC} {SUBNET} {SG} {VOL}
{INSTANCE} {ENI} {LAUNCH_TEMPLATE} {EIP} {NAT}
ip-192-0-2-10.ec2.internal   Ready    ip-192-0-2-10   ip-192-0-2-20.ec2.internal
geodispatch:core-cefc6708445d0de835df032982  core-eks-node-group-5f6ab62ab9d13bdefa452947a0
eks-core-cefc6708445d0de835df032982-6ad13b44-fc1d-341b-2ca4-d5b8c9b23d7f
pvc-1bf8d89f-ebcd-43e8-88c9-50d5425ebbf8
947c11e93414440d967ce102985cf4c8lA5ubWIM  0123456789abcdef0123456789abcdef
{IAM_ID}
api_allowed_cidrs = ["{MY_IP}/32"]   public {PUBLIC_IP}   private {PRIVATE_IP}
budget_email = "{EMAIL}"
{DB_URL}
{REDIS_URL}
/home/{LINUX_USER}/geodispatch-work/run and {WSL_USERS_DIR}{WSL_WIN_USER}/AppData
{USERS_DIR}{OTHER_USER}\\Documents\\notes.txt
{GITBASH_USERS_DIR}{GITBASH_USER}/bin and \\\\wsl.localhost\\Ubuntu\\home\\{UNC_USER}\\work
vscode-remote://wsl+ubuntu/home/{REMOTE_USER}/geodispatch
ref_{IAM_ID}_end x_{SUBNET}_y
{WSL_FORM_LINES}
{IAM_ID_LINE}
{USERS_DIR}{USER}\\AppData\\Local\\Temp\\x.txt
{USERS_DIR}{USER}\\.kube\\config and {USERS_DIR_FWD}{USER}/AppData/Local/Temp/tool/s/{OTHER_NUMBER}/work
"""

MUST_NOT_REMAIN = [
    ACCOUNT, MY_IP, EMAIL, PUBLIC_IP, ARN_PREFIX,
    "elb.amazonaws.com", "eks.amazonaws.com", "ec2.us-east-1", VPC[:8], VOL[:8],
    "ip-192-0-2", "cefc6708", "5f6ab62a", "6ad13b44", "1bf8d89f", "947c11e9", "0123456789abcdef0123",
    IAM_ID[:11], PASSWORD, USER, OTHER_NUMBER, LINUX_USER, OTHER_USER, WSL_WIN_USER,
    GITBASH_USER, UNC_USER, REMOTE_USER, SUBNET, *[name for _, name, _ in WSL_FORMS], *IAM_IDS,
]
MUST_APPEAR = [
    "<arn>", "<account-id>.dkr.ecr.us-east-1.amazonaws.com", "<alb-dns-name>", "<eks-endpoint>",
    "<aws-endpoint>", "<vpc-id-1>", "<volume-id-1>", "<node-1>", "<node-2>", "<my-ip>",
    "<public-ip>", "<email>", "<user>:<password>@", "core-<suffix>", "pvc-<uuid-", "<request-id>",
    "<iam-id>", PRIVATE_IP, USERS_DIR + "<user>", "<temp-dir>", "redis://<user>:<password>@cache",
    "/home/<user>/geodispatch-work", WSL_USERS_DIR + "<user>/AppData", GITBASH_USERS_DIR + "<user>/bin",
    "\\\\wsl.localhost\\Ubuntu\\home\\<user>\\work", "wsl+ubuntu/home/<user>/geodispatch",
    "FileSystem::\\\\wsl.localhost\\Ubuntu\\home\\<user>>", "wsl%2Bubuntu/home/<user>/geodispatch",
    _cat("\\\\wsl$", "\\Ubuntu\\home\\<user>\\work"), "//wsl.localhost/Ubuntu/home/<user>/work",
    "\\\\?\\UNC\\wsl.localhost\\Ubuntu\\home\\<user>\\work", "/home//<user>/work", _cat("/c", "/Users//<user>/bin"),
    "file://wsl%24/Ubuntu/home/<user>/work",
]

FAKE_ALB = "k8s-geodispatch-xxxx-1234567890.us-east-1.elb.amazonaws.com"


def terminal_capture_checks(keep: Path | None) -> list[str]:
    """End to end, with files: a terminal capture from a saved file, with a fake ALB
    hostname in the title, the shown command and the output. Every written file must
    have it replaced by <alb-dns-name>. The capture must also refuse a private value that
    no rule can redact (an unknown 12-digit number), and then write nothing."""
    failures: list[str] = []
    with tempfile.TemporaryDirectory(prefix="docs-capture-selftest-") as tmp:
        out = keep or Path(tmp) / "out"
        env = dict(os.environ, DOCS_CAPTURE_RAW_DIR=str(Path(tmp) / "raw"))
        saved = Path(tmp) / "saved.txt"
        saved.write_text(f"NAME      HOSTS   ADDRESS\ngeodispatch-api   *   {FAKE_ALB}\n", encoding="utf-8")
        proc = subprocess.run([sys.executable, str(HERE / "capture_cmd.py"), "--name", "selftest-alb-cmd",
                               "--out-dir", str(out), "--title", f"Ingress {FAKE_ALB}", "--from-file", str(saved),
                               "--display-cmd", f"curl http://{FAKE_ALB}/health"],
                              capture_output=True, text=True, env=env)
        if proc.returncode != 0:
            failures.append(f"terminal capture failed: {_one_line(proc.stderr)}")
        for name in ("selftest-alb-cmd.txt", "selftest-alb-cmd.svg", "selftest-alb-cmd.png"):
            path = out / name
            if not path.exists():
                failures.append(f"missing output {name}")
                continue
            if name.endswith(".png"):
                continue
            content = html.unescape(path.read_text(encoding="utf-8"))  # SVG stores < as &lt;
            if FAKE_ALB in content or "elb.amazonaws.com" in content:
                failures.append(f"{name}: ALB hostname left in the file")
            if "<alb-dns-name>" not in content:
                failures.append(f"{name}: <alb-dns-name> missing")

        leaky = Path(tmp) / "leaky.txt"
        leaky.write_text(f"account {UNKNOWN_ACCOUNT}\n", encoding="utf-8")
        refused_out = Path(tmp) / "refused"
        proc = subprocess.run([sys.executable, str(HERE / "capture_cmd.py"), "--name", "selftest-leaky",
                               "--out-dir", str(refused_out), "--title", "leaky", "--from-file", str(leaky),
                               "--display-cmd", "cat leaky.txt"], capture_output=True, text=True, env=env)
        if proc.returncode != 2 or "12-digit number" not in proc.stderr:
            failures.append(f"terminal capture: an unknown 12-digit number was not refused by the leak "
                            f"check (exit {proc.returncode}): {_one_line(proc.stderr)}")
        if refused_out.exists() and any(refused_out.iterdir()):
            failures.append("terminal capture: a refused capture still wrote files")

        # The marker (--shown) and the stamp (--recorded-at) are drawn too: a public address
        # in them is taken out, and a value no rule can take out is refused.
        two = Path(tmp) / "two.txt"
        two.write_text("first line\nsecond line\n", encoding="utf-8")
        marked_out = Path(tmp) / "marked"
        proc = subprocess.run([sys.executable, str(HERE / "capture_cmd.py"), "--name", "selftest-marked",
                               "--out-dir", str(marked_out), "--title", "marked", "--from-file", str(two),
                               "--display-cmd", "cat two.txt", "--tail", "1",
                               "--shown", f"the line from {PUBLIC_IP}", "--recorded-at", f"2027-01-01 from {PUBLIC_IP}"],
                              capture_output=True, text=True, env=env)
        if proc.returncode != 0:
            failures.append(f"terminal capture with a marker failed: {_one_line(proc.stderr)}")
        for name in ("selftest-marked.txt", "selftest-marked.svg"):
            path = marked_out / name
            if not path.exists():
                failures.append(f"{name}: not written")
                continue
            content = html.unescape(path.read_text(encoding="utf-8"))
            if PUBLIC_IP in content or content.count("<public-ip>") < 2:
                failures.append(f"{name}: a public address in the marker or the stamp was not taken out")
        for flag, value in (("--shown", f"the line for {UNKNOWN_ACCOUNT}"), ("--recorded-at", f"run {UNKNOWN_ACCOUNT}")):
            refused2 = Path(tmp) / f"refused{flag}"
            args = ["--tail", "1", "--shown", "one line"] if flag == "--recorded-at" else ["--tail", "1"]
            proc = subprocess.run([sys.executable, str(HERE / "capture_cmd.py"), "--name", "selftest-leaky2",
                                   "--out-dir", str(refused2), "--title", "leaky", "--from-file", str(two),
                                   "--display-cmd", "cat two.txt", *args, flag, value],
                                  capture_output=True, text=True, env=env)
            if proc.returncode != 2 or "12-digit number" not in proc.stderr:
                failures.append(f"terminal capture: an unknown 12-digit number in {flag} was not refused "
                                f"(exit {proc.returncode}): {_one_line(proc.stderr)}")
            if refused2.exists() and any(refused2.iterdir()):
                failures.append(f"terminal capture: a capture refused for {flag} still wrote files")
    return failures


def main() -> int:
    keep = Path(sys.argv[sys.argv.index('--keep') + 1]) if '--keep' in sys.argv else None
    failures = []
    redacted = redact(SAMPLE, FAKE, _Numberer())
    for item in MUST_NOT_REMAIN:
        if item in redacted:
            failures.append(f"still present after redaction: {item}")
    for item in MUST_APPEAR:
        if item not in redacted:
            failures.append(f"expected placeholder missing: {item}")
    if redacted.count("<node-1>") != 2:
        failures.append("the same node should map to the same placeholder twice")
    leaks_after = find_leaks(redacted, FAKE)
    if leaks_after:
        failures += [f"leak check flagged redacted text: line {l.line} {l.rule} {l.snippet}" for l in leaks_after]
    leaks_before = {l.rule for l in find_leaks(SAMPLE, FAKE)}
    for rule in ("ARN", "account ID", "your IP", "your email", "resource ID", "node hostname", "UUID",
                 "amazonaws.com hostname", "public IPv4 address", "credentials in URL", "IAM ID or access key",
                 "your user name", "Windows user path", "Linux user path", "WSL user path",
                 "WSL home path seen from Windows", "WSL home path in a VS Code URI"):
        if rule not in leaks_before:
            failures.append(f"leak check missed: {rule}")
    # Each other form of a WSL home folder or a users folder is flagged on its own.
    for form, _, rule in WSL_FORMS:
        if rule not in {l.rule for l in find_leaks(form, FAKE)}:
            failures.append(f"leak check missed: {rule}, in {form}")
    if not find_leaks(f"unknown account {UNKNOWN_ACCOUNT} appears here", FAKE):
        failures.append("leak check missed an unknown 12-digit number")
    # 13-digit epoch milliseconds (as in a dashboard URL's time range) are not an account ID.
    if find_leaks("http://127.0.0.1:3000/d/geodispatch?orgId=1&from=1797415200000&to=1797416400000", FAKE):
        failures.append("leak check flagged 13-digit epoch milliseconds")
    # Addresses in the documentation ranges are not private: kept, and not flagged.
    for doc in ("192.0.2.10", "198.51.100.200", "203.0.113.7"):
        if redact(f"peer {doc}", FAKE, _Numberer()) != f"peer {doc}" or find_leaks(f"peer {doc}", FAKE):
            failures.append(f"a documentation address was redacted or flagged: {doc}")
    if find_leaks(f"node {PRIVATE_IP}", FAKE):
        failures.append("a private node address was flagged")
    # A URL password with no user name is flagged on its own (not only beside DB_URL).
    if "credentials in URL" not in {l.rule for l in find_leaks(REDIS_URL, FAKE)}:
        failures.append("leak check missed: a URL password with no user name")
    # User names the environment does not give (a WSL user's, from PowerShell) can be added.
    saved_env = os.environ.get("DOCS_CAPTURE_USERNAMES")
    os.environ["DOCS_CAPTURE_USERNAMES"] = ",".join(ENV_USERS)
    try:
        loaded = load_private_values()
    finally:
        if saved_env is None:
            del os.environ["DOCS_CAPTURE_USERNAMES"]
        else:
            os.environ["DOCS_CAPTURE_USERNAMES"] = saved_env
    if not set(ENV_USERS) <= loaded.usernames:
        failures.append("DOCS_CAPTURE_USERNAMES was not read into the user names")
    for cmd in ("kubectl -n geodispatch get secret geodispatch-db -o yaml", "terraform show",
                "terraform output -json", "kubectl exec pod -- printenv", "aws ecr get-login-password"):
        if not forbidden_reason(cmd):
            failures.append(f"command not refused: {cmd}")
    for cmd in ("kubectl -n geodispatch get pods,pvc -o wide", "terraform output -json api_allowed_cidrs"):
        if forbidden_reason(cmd):
            failures.append(f"harmless command refused: {cmd}")
    failures += terminal_capture_checks(keep)

    # PowerShell CLIXML and user/computer names outside paths.
    # The rule matches the CLIXML header and <Objs Version=, whatever the version.
    clixml = f'#< CLIXML\n<Objs Version="1.1"><S N="User">{COMPUTER}\\{USER}</S></Objs>'
    rules = {l.rule for l in find_leaks(clixml, FAKE)}
    for rule in ("PowerShell CLIXML (serialized objects)", "your user name", "your computer name"):
        if rule not in rules:
            failures.append(f"leak check missed: {rule}")
    plain = redact(f"signed in as {COMPUTER}\\{USER} on {COMPUTER}", FAKE, _Numberer())
    if plain != "signed in as <computer>\\<user> on <computer>":
        failures.append(f"user/computer name not redacted: {plain!r}")

    print("--- redacted sample ---")
    print(redacted)
    if failures:
        print("SELFTEST FAILED:")
        for f in failures:
            print("  " + f)
        return 1
    print(f"SELFTEST PASSED ({len(MUST_NOT_REMAIN)} removals, {len(MUST_APPEAR)} placeholders, "
          f"{len(leaks_before)} leak rules triggered on the raw sample; fake ALB hostname redacted in "
          f"the title, command and output of a terminal capture; an unredactable value refused)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
