# split_notes.py <repo> split|prove
# split: move every dated section ("## YYYY-MM-DD: title", outside code fences) of
#   docs/engineering-notes.md, word for word, into docs/notes/<date>-<slug>.md. The only
#   change to a moved line: a relative link target gains one "../" (the files are one
#   folder deeper). docs/engineering-notes.md keeps its header (the lines before the first
#   section) word for word, followed by a dated list linking to the files. Links from
#   other docs/*.md files to anchors in the old file are pointed at the file holding them.
# prove <old-file>: checks, against the old file, that
#   - the header is unchanged;
#   - each dated section is in a file of its own, listed in the old order: the list's
#     n-th entry has the n-th section's date, title and file name, and that file holds
#     exactly that section (one dated heading, every line of it, nothing else), with only
#     the "../" added to relative link targets, none of which is inside a fenced block
#     (``` or ~~~, indented or not) or inline code; a code block marked only by a
#     four-space indent is not recognised;
#   - each entry listed after the moved ones (a newer file) holds one dated heading, the
#     one its list line names, that is not a moved section's, and holds no moved section
#     or moved section's heading, so no old section is in two files;
#   - every file in docs/notes/ is listed, and none twice;
#   - and, as a last check, the old file rebuilt from the header and the moved files is
#     the same, byte for byte. The checks above imply this one, so no planted fault can
#     reach it alone; it stays as a second, independent way of saying the same.
# The move was made from c185dd1's notes, in pull request #36. To check it again, with
# that pull request's last commit and its own copy of this script (later entries and
# edits are not part of it):
#   M=$(git log --merges --grep='^Merge pull request #36 ' --format=%H -1 main)
#   git worktree add /tmp/split-check "$M^2" && cd /tmp/split-check
#   git show c185dd1:docs/engineering-notes.md > /tmp/old-notes.md
#   python3 tools/split_notes.py . prove /tmp/old-notes.md
# In that commit, the list's last line (the evening entry of 2026-12-23) was added by hand.
import os, re, sys

LINK = re.compile(r"\]\((?!https?:|#|mailto:)([^)\s]+)\)")
HEAD = re.compile(r"^## (\d{4}-\d{2}-\d{2}): (.+)$")
INDEX_START = "## Entries"
INDEX_INTRO = [
    INDEX_START,
    "",
    "Each dated entry is a file of its own in [notes/](notes/), one per pull request or",
    "session, listed here oldest first. Until 2026-12-23 they were sections of this file; they",
    "were moved word for word, with only relative links adjusted for the folder. A pull",
    "request adds only its own file; each session's dated entry brings this list up to date,",
    "so that pull requests open at the same time do not all change the same lines. In the",
    "entries, as above, `evidence/<date>/<file>` means a file in that local evidence folder.",
    "",
]
ITEM = re.compile(r"^- (\d{4}-\d{2}-\d{2}): \[(.+)\]\(notes/([^)]+)\)$")


def sections(lines):
    """Split into header and [(date, title, lines)], ignoring '## ' inside fences."""
    header, secs, fence = [], [], False
    for ln in lines:
        if ln.startswith("```"):
            fence = not fence
        m = None if fence else HEAD.match(ln)
        if m:
            secs.append((m.group(1), m.group(2), [ln]))
        elif secs:
            secs[-1][2].append(ln)
        else:
            header.append(ln)
    return header, secs


def slug(date, title, used):
    s = re.sub(r"[^a-z0-9]+", "-", title.lower()).strip("-")
    name, n = f"{date}-{s}.md", 2
    while name in used:
        name, n = f"{date}-{s}-{n}.md", n + 1
    used.add(name)
    return name


def deeper(ln):
    return LINK.sub(lambda m: "](../" + m.group(1) + ")", ln)


def shallower(ln):
    def back(m):
        t = m.group(1)
        assert t.startswith("../"), t
        return "](" + t[3:] + ")"
    return LINK.sub(back, ln)


def in_code(lines):
    """How many link rewrites fall inside a fenced block or inline code."""
    n, fence = 0, False
    for ln in lines:
        if ln.lstrip().startswith(("```", "~~~")):
            fence = not fence
            continue
        for m in LINK.finditer(ln):
            if fence or ln[:m.start()].count("`") % 2 == 1:
                n += 1
    return n


def split(repo):
    p = os.path.join(repo, "docs", "engineering-notes.md")
    text = open(p, encoding="utf-8", newline="").read()
    lines = text.split("\n")
    header, secs = sections(lines)
    os.makedirs(os.path.join(repo, "docs", "notes"), exist_ok=False)
    used, items = set(), []
    for i, (date, title, body) in enumerate(secs):
        name = slug(date, title, used)
        with open(os.path.join(repo, "docs", "notes", name), "w", encoding="utf-8", newline="") as f:
            f.write(moved_text(secs, i))
        items.append(f"- {date}: [{title}](notes/{name})")
    new = header + INDEX_INTRO + items + [""]
    with open(p, "w", encoding="utf-8", newline="") as f:
        f.write("\n".join(new))
    print(f"{len(secs)} sections moved; header {len(header)} lines kept")
    inbound(repo)


def moved_text(secs, i):
    """The i-th section as its file holds it: every file but the last ends with the
    newline that ended the section's last line."""
    content = "\n".join(deeper(ln) for ln in secs[i][2])
    return content if i == len(secs) - 1 else content + "\n"


def gh_slug(h):
    return re.sub(r"[^\w\- ]", "", h.strip().lower()).replace(" ", "-")


def inbound(repo):
    """Point links to engineering-notes.md#anchor (from docs/*.md) at the note holding it."""
    d = os.path.join(repo, "docs", "notes")
    where = {}
    for n in sorted(os.listdir(d)):
        for ln in open(os.path.join(d, n), encoding="utf-8"):
            m = re.match(r"^#+ (.+)$", ln.rstrip("\n"))
            if m:
                where.setdefault(gh_slug(m.group(1)), []).append(n)
    for n in sorted(os.listdir(os.path.join(repo, "docs"))):
        f = os.path.join(repo, "docs", n)
        if not n.endswith(".md") or n == "engineering-notes.md":
            continue
        s = open(f, encoding="utf-8", newline="").read()
        def to(m):
            a = m.group(1)
            hits = where.get(a, [])
            assert len(hits) == 1, (n, a, hits)
            print(f"  {n}: engineering-notes.md#{a} -> notes/{hits[0]}#{a}")
            return f"](notes/{hits[0]}#{a})"
        t = re.sub(r"\]\(engineering-notes\.md#([^)\s]+)\)", to, s)
        if t != s:
            open(f, "w", encoding="utf-8", newline="").write(t)


def prove(repo, old):
    read = lambda p: open(p, encoding="utf-8", newline="").read()
    notes = os.path.join(repo, "docs", "notes")
    new = read(os.path.join(repo, "docs", "engineering-notes.md")).split("\n")
    k = new.index(INDEX_START)
    items = [ITEM.match(ln) for ln in new[k:] if ITEM.match(ln)]
    names = [m.group(3) for m in items]
    want = read(old)
    old_header, old_secs = sections(want.split("\n"))
    bad = []
    if new[:k] != old_header:
        bad.append("the header differs from the old file's")
    if len(set(names)) != len(names):
        bad.append("a file is listed twice")
    if len(items) < len(old_secs):
        bad.append(f"{len(items)} entries listed, fewer than the old file's {len(old_secs)} sections")
    used, code = set(), 0
    for i, (date, title, body) in enumerate(old_secs):
        name = slug(date, title, used)
        if i >= len(items):
            break
        got = (items[i].group(1), items[i].group(2), items[i].group(3))
        if got != (date, title, name):
            bad.append(f"entry {i + 1} is {got}, want {(date, title, name)}")
        p = os.path.join(notes, got[2])
        if not os.path.exists(p):
            bad.append(f"entry {i + 1}: no file {got[2]}")
            continue
        c, w = read(p), moved_text(old_secs, i)
        if c != w:
            a, b = c.split("\n"), w.split("\n")
            j = next((j for j in range(min(len(a), len(b))) if a[j] != b[j]), min(len(a), len(b)))
            bad.append(f"{got[2]} is not its section alone: it differs at its line {j + 1} "
                       f"({len(a)} lines, the section {len(b)})")
        _, own = sections(c.split("\n"))
        if len(own) != 1:
            bad.append(f"{got[2]} holds {len(own)} dated headings, not 1")
        code += in_code(body)
    if code:
        bad.append(f"{code} link rewrites fall inside code, where they are not links")
    old_keys = {(d, t) for d, t, _ in old_secs}
    old_heads = {b[0] for _, _, b in old_secs}
    old_texts = {moved_text(old_secs, i) for i in range(len(old_secs))}
    for m in items[len(old_secs):]:
        date, title, name = m.group(1), m.group(2), m.group(3)
        p = os.path.join(notes, name)
        if not os.path.exists(p):
            bad.append(f"added entry {name}: no file")
            continue
        c = read(p)
        _, own = sections(c.split("\n"))
        if len(own) != 1:
            bad.append(f"added {name} holds {len(own)} dated headings, not 1")
        elif own[0][:2] != (date, title):
            bad.append(f"added {name}: its heading names {own[0][:2]}, its list line {(date, title)}")
        if (date, title) in old_keys:
            bad.append(f"added {name} has the date and title of a moved section")
        if c in old_texts or any(ln in old_heads for ln in c.split("\n")):
            bad.append(f"added {name} holds a moved section or a moved section's heading")
    unlisted = [f for f in sorted(os.listdir(notes)) if f not in names]
    if unlisted:
        bad.append(f"files in docs/notes not listed: {unlisted}")
    moved, added = names[:len(old_secs)], names[len(old_secs):]
    rebuilt = "\n".join(new[:k]) + "\n"
    try:
        for n in moved:
            if os.path.exists(os.path.join(notes, n)):
                rebuilt += "\n".join(shallower(ln) for ln in read(os.path.join(notes, n)).split("\n"))
    except AssertionError as e:
        bad.append(f"a moved file has a relative link without the added \"../\": {e}")
        rebuilt = want  # the rebuild cannot be made; the problem is reported above
    if rebuilt != want:
        a, b = rebuilt.split("\n"), want.split("\n")
        i = next((i for i in range(min(len(a), len(b))) if a[i] != b[i]), min(len(a), len(b)))
        bad.append(f"DIFFERENT at line {i + 1}: rebuilt {a[i:i+1]} old {b[i:i+1]} (lengths {len(a)}, {len(b)})")
    print(f"old file: {len(old_secs)} sections, {len(want.split(chr(10)))} lines, {len(want.encode())} bytes; "
          f"entries listed after them: {added}")
    for b in bad:
        print("PROBLEM:", b)
    if bad:
        sys.exit(1)
    print(f"IDENTICAL: each of the {len(old_secs)} sections is its own file, listed in order with its "
          "date and title, holding that section alone with only the links' added \"../\"; the old file "
          "is rebuilt byte for byte; each entry after them holds one new dated entry of its own")


if __name__ == "__main__":
    repo, cmd = sys.argv[1], sys.argv[2]
    split(repo) if cmd == "split" else prove(repo, sys.argv[3])
