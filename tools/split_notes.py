# split_notes.py <repo> split|prove
# split: move every dated section ("## YYYY-MM-DD: title", outside code fences) of
#   docs/engineering-notes.md, word for word, into docs/notes/<date>-<slug>.md. The only
#   change to a moved line: a relative link target gains one "../" (the files are one
#   folder deeper). docs/engineering-notes.md keeps its header (the lines before the first
#   section) word for word, followed by a dated list linking to the files.
# prove <old-file>: rebuild the old file from the new header and the files, in the list's
#   order, with that "../" taken off again, and compare byte for byte with <old-file>. Also
#   checks that every file in docs/notes/ is in the list once, and each listed file once.
# The move was made on 2026-12-23 from commit c185dd1. To check it again, from the repo:
#   git show c185dd1:docs/engineering-notes.md > old-notes.md
#   python3 tools/split_notes.py . prove old-notes.md
# Entries listed after the moved ones (newer files) are reported, not rebuilt.
import os, re, sys

LINK = re.compile(r"\]\((?!https?:|#|mailto:)([^)\s]+)\)")
HEAD = re.compile(r"^## (\d{4}-\d{2}-\d{2}): (.+)$")
INDEX_START = "## Entries"
INDEX_INTRO = [
    INDEX_START,
    "",
    "Each dated entry is a file of its own in [notes/](notes/), one per pull request or",
    "session, newest last. Until 2026-12-23 they were sections of this file; they were moved",
    "word for word, with only relative links adjusted for the folder.",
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


def split(repo):
    p = os.path.join(repo, "docs", "engineering-notes.md")
    text = open(p, encoding="utf-8", newline="").read()
    lines = text.split("\n")
    header, secs = sections(lines)
    os.makedirs(os.path.join(repo, "docs", "notes"), exist_ok=False)
    used, items = set(), []
    for i, (date, title, body) in enumerate(secs):
        name = slug(date, title, used)
        last = i == len(secs) - 1
        content = "\n".join(deeper(ln) for ln in body)
        if not last:
            content += "\n"  # the newline that ended this section's last line
        with open(os.path.join(repo, "docs", "notes", name), "w", encoding="utf-8", newline="") as f:
            f.write(content)
        items.append(f"- {date}: [{title}](notes/{name})")
    new = header + INDEX_INTRO + items + [""]
    with open(p, "w", encoding="utf-8", newline="") as f:
        f.write("\n".join(new))
    print(f"{len(secs)} sections moved; header {len(header)} lines kept")
    inbound(repo)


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
    p = os.path.join(repo, "docs", "engineering-notes.md")
    new = open(p, encoding="utf-8", newline="").read().split("\n")
    k = new.index(INDEX_START)
    header = new[:k]
    names = [ITEM.match(ln).group(3) for ln in new[k:] if ITEM.match(ln)]
    files = sorted(os.listdir(os.path.join(repo, "docs", "notes")))
    assert len(set(names)) == len(names), "a file listed twice"
    _, old_secs = sections(open(old, encoding="utf-8", newline="").read().split("\n"))
    moved, added = names[:len(old_secs)], names[len(old_secs):]
    print(f"old file: {len(old_secs)} sections; entries added after them: {added}")
    unlisted = [f for f in files if f not in names]
    assert not unlisted, f"files in docs/notes not listed: {unlisted}"
    rebuilt = "\n".join(header) + "\n"
    for n in moved:  # every file but the last ends with the newline its last line had
        c = open(os.path.join(repo, "docs", "notes", n), encoding="utf-8", newline="").read()
        rebuilt += "\n".join(shallower(ln) for ln in c.split("\n"))
    want = open(old, encoding="utf-8", newline="").read()
    extra = [f for f in files if f not in moved]
    print(f"listed files: {len(moved)}; files in docs/notes not moved from the old file: {extra}")
    if rebuilt != want:
        a, b = rebuilt.split("\n"), want.split("\n")
        i = next((i for i in range(min(len(a), len(b))) if a[i] != b[i]), min(len(a), len(b)))
        print(f"DIFFERENT at line {i + 1}: rebuilt {a[i:i+1]} old {b[i:i+1]} (lengths {len(a)}, {len(b)})")
        sys.exit(1)
    print(f"IDENTICAL: the old file ({len(want.split(chr(10)))} lines, {len(want.encode())} bytes) "
          "is rebuilt byte for byte from the kept header and the moved files")


if __name__ == "__main__":
    repo, cmd = sys.argv[1], sys.argv[2]
    split(repo) if cmd == "split" else prove(repo, sys.argv[3])
