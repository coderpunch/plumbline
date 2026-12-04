#!/usr/bin/env python3
"""Coverage proof of Section 13.3.3 of docs/specification/.

Run from the repository root:

    python3 -I tools/coverage.py

The script reads the files as text. It makes the checks of Section 13.3.3
that tools/spec_check.py does not do (Section 13.4.2):

1. Each FR and NFR ID of Section 1.3 and Section 1.4 is in the column
   Requirements of one or more catalogue rows.
3. Each requirement has a test at the level that its column Verification
   names. The level rule of Section 13.1.1 applies. A named test (for example
   T13) must be in the list of the requirement.
4. Each test ID in the matrix of Section 13.3.4 exists in the catalogue. The
   matrix and the catalogue give the same tests for each requirement.
5. The catalogue has each of T1 to T14, V1 to V3 and D1 to D4, and no test ID
   two times.
7. ST-01 to ST-19 are the "New" rows of the table of Section 11.14, with the
   same names and in the same order.
8. Each requirement has one or more listed tests that are due at its
   milestone or earlier (ADR-031).

The catalogue is the set of tables of Section 13.2 with the columns ID, Test,
Method and pass condition, Env, M and Requirements. The exit code is 0 if no
check fails, and 1 if a check fails. An optional argument gives another
repository root (the tests use it).
"""
import os
import re
import sys

REQ_FILE = "01-requirements.md"
TEST_FILE = "13-testing-milestones.md"
SEC_FILE = "11-security.md"
CATALOGUE_HEADER = "| ID | Test | Method and pass condition | Env | M | Requirements |"
MATRIX_HEADER = "| Requirement | M | Kind | Tests |"
REQ_RE = re.compile(r"\b(?:FR|NFR)-[A-Z]+-\d{3}\b")
TEST_RE = re.compile(r"^(?:T\d{1,2}|V\d|D\d|[A-Z]{2}-\d{2})$")
LEVELS = ("unit", "integration", "conformance", "end-to-end", "measurement", "inspection")

# Section 13.1.1: the level of each family, and the level of each
# environment for the families CT, ST, DT and SP. XT: "The chaos tests (XT)
# are end-to-end tests with a fault."
FAMILY_LEVEL = {
    "UT": "unit",
    "IT": "integration",
    "KT": "integration",
    "CT": "conformance",
    "ET": "end-to-end",
    "XT": "end-to-end",
    "T": "measurement",
    "V": "measurement",
    "D": "measurement",
    "SP": "measurement",
    "MT": "measurement",
    "IN": "inspection",
}
ENV_FAMILIES = {"CT", "ST", "DT", "SP"}
ENV_LEVEL = {
    "go": "unit",
    "pg": "integration",
    "kind": "integration",
    "img": "integration",
    "tf": "integration",
    "apps": "integration",
    "h3x": "end-to-end",
    "rev": "inspection",
}
# Section 13.1.1: "End-to-end | ET, KT-05, ...".
TEST_LEVEL = {"KT-05": "end-to-end"}
KEPT_IDS = [f"T{n}" for n in range(1, 15)] + [f"V{n}" for n in range(1, 4)] + [f"D{n}" for n in range(1, 5)]


def read(spec, name):
    with open(os.path.join(spec, name), encoding="utf-8") as handle:
        return handle.read()


def lines_outside_fences(text):
    fence = False
    for line in text.split("\n"):
        if line.startswith("```"):
            fence = not fence
            continue
        if not fence:
            yield line


def cells(line):
    """The cells of a table row. Only the first and the last columns are
    split exactly; a middle cell can hold a | in code."""
    return [c.strip() for c in line.strip().strip("|").split(" | ")]


def section_lines(text, start, end):
    """The lines from the heading that starts with start to the next
    heading that starts with end (or the file end)."""
    inside = False
    for line in lines_outside_fences(text):
        if line.startswith(start):
            inside = True
        elif inside and end and line.startswith(end):
            return
        if inside:
            yield line


def tables(lines, header):
    """The data rows of each table with the given header line."""
    rows, current = [], None
    for line in lines:
        if line.strip() == header:
            current = "separator"
            continue
        if current == "separator":
            current = "rows"
            continue
        if current == "rows":
            if line.startswith("|"):
                rows.append(line)
                continue
            current = None
    return rows


def requirements(spec):
    """{ID: verification cell} of the rows of Section 1.3 and Section 1.4."""
    out = {}
    for line in section_lines(read(spec, REQ_FILE), "## 1.3 ", "## 1.5 "):
        c = cells(line)
        if line.startswith("| ") and REQ_RE.fullmatch(c[0]):
            out[c[0]] = c[-1]
    return out


def catalogue(spec):
    """The rows of the catalogue tables of Section 13.2, in order."""
    lines = section_lines(read(spec, TEST_FILE), "## 13.2 ", "## 13.3 ")
    out = []
    for line in tables(lines, CATALOGUE_HEADER):
        first = line.strip().strip("|").split(" | ", 2)
        last = line.strip().strip("|").rsplit(" | ", 3)
        out.append({
            "id": first[0].strip(),
            "name": first[1].strip(),
            "env": [e.strip().strip("`") for e in last[1].split(",")],
            "m": last[2].strip(),
            "reqs": REQ_RE.findall(last[3]),
        })
    return out


def matrix(spec):
    """[(requirement, M, [tests])] of Section 13.3.4."""
    lines = section_lines(read(spec, TEST_FILE), "### 13.3.4 ", "## 13.4 ")
    out = []
    for line in tables(lines, MATRIX_HEADER):
        c = cells(line)
        out.append((c[0], c[1], [t.strip() for t in c[3].split(",") if t.strip()]))
    return out


def new_security_tests(spec):
    """The names of the rows with "New" of the table of Section 11.14."""
    lines = section_lines(read(spec, SEC_FILE), "## 11.14 ", "## 11.15 ")
    return [cells(r)[0] for r in tables(lines, "| Test | What it checks | Threats | ID |") if cells(r)[-1] == "New"]


def environments(spec):
    """The environment codes of the table of Section 13.1.2."""
    lines = section_lines(read(spec, TEST_FILE), "### 13.1.2 ", "### 13.1.3 ")
    return {cells(r)[0].strip("`") for r in tables(lines, "| Code | Environment | Content |")}


def family(test_id):
    return re.match(r"^[A-Z]+", test_id).group(0)


def levels(row):
    """The levels at which a catalogue row counts (Section 13.1.1)."""
    out = set()
    fam = family(row["id"])
    if row["id"] in TEST_LEVEL:
        out.add(TEST_LEVEL[row["id"]])
    elif fam in FAMILY_LEVEL:
        out.add(FAMILY_LEVEL[fam])
    if fam in ENV_FAMILIES:
        out.update(ENV_LEVEL[e] for e in row["env"] if e in ENV_LEVEL)
    return out


def milestone(value):
    match = re.fullmatch(r"M(\d)", value)
    return int(match.group(1)) if match else None


def check(root):
    """Runs the checks on the specification under root. It returns the
    problems and the lines of the summary."""
    spec = os.path.join(root, "docs", "specification")
    problems = []
    reqs = requirements(spec)
    rows = catalogue(spec)
    envs = environments(spec)
    by_id = {}
    listed = {r: [] for r in reqs}

    # Check 5: the kept IDs, and no test ID two times.
    for row in rows:
        if not TEST_RE.match(row["id"]):
            problems.append(f"check 5: catalogue row {row['id']!r} has no test ID")
            continue
        if row["id"] in by_id:
            problems.append(f"check 5: test {row['id']} has two catalogue rows")
        by_id[row["id"]] = row
        if milestone(row["m"]) is None:
            problems.append(f"check 8: test {row['id']} has the milestone {row['m']!r}, not M0 to M7")
        for env in row["env"]:
            if env not in envs or env not in ENV_LEVEL:
                problems.append(f"check 3: test {row['id']} has the environment {env!r}, not one of Section 13.1.2")
        for r in row["reqs"]:
            if r in listed and row["id"] not in listed[r]:
                listed[r].append(row["id"])
    missing = [t for t in KEPT_IDS if t not in by_id]
    for t in missing:
        problems.append(f"check 5: the kept test {t} is not in the catalogue")

    # Check 1: each requirement is in one or more catalogue rows.
    for r in reqs:
        if not listed[r]:
            problems.append(f"check 1: {r} is in no Requirements column of the catalogue")

    # Check 3: a test at the level of the column Verification.
    at_level = 0
    for r, verification in reqs.items():
        named = re.fullmatch(r"(?:T\d{1,2}|V\d|D\d)(?:, (?:T\d{1,2}|V\d|D\d))*", verification)
        if named:
            bad = [t for t in verification.split(", ") if t not in listed[r]]
            for t in bad:
                problems.append(f"check 3: {r} names the test {t} in its column Verification, but the test does not list it")
            if not bad:
                at_level += 1
            continue
        match = re.search(r"\((" + "|".join(LEVELS) + r")\)", verification)
        if not match:
            problems.append(f"check 3: {r} has the column Verification {verification!r} without a level")
            continue
        level = match.group(1)
        if any(level in levels(by_id[t]) for t in listed[r] if t in by_id):
            at_level += 1
        else:
            problems.append(f"check 3: {r} has no test at the level {level} (tests: {', '.join(listed[r]) or 'none'})")

    # Check 4 and check 8: the matrix.
    rows_m = matrix(spec)
    seen = {}
    equal = due = 0
    for r, m, tests in rows_m:
        if r in seen:
            problems.append(f"check 4: {r} has two matrix rows")
        seen[r] = True
        if r not in reqs:
            problems.append(f"check 4: the matrix row {r} is not a requirement of Section 1")
            continue
        unknown = [t for t in tests if t not in by_id]
        for t in unknown:
            problems.append(f"check 4: the matrix row {r} names {t}, which is not in the catalogue")
        if sorted(tests) != sorted(listed[r]):
            problems.append(f"check 4: {r}: the matrix gives {', '.join(tests)}, the catalogue gives {', '.join(listed[r])}")
        else:
            equal += 1
        req_m = milestone(m)
        if req_m is None:
            problems.append(f"check 8: the matrix row {r} has the milestone {m!r}, not M0 to M7")
            continue
        test_ms = [milestone(by_id[t]["m"]) for t in tests if t in by_id and milestone(by_id[t]["m"]) is not None]
        if test_ms and min(test_ms) <= req_m:
            due += 1
        else:
            problems.append(f"check 8: {r} ({m}) has no listed test that is due at {m} or earlier")
    for r in reqs:
        if r not in seen:
            problems.append(f"check 4: {r} has no row in the matrix of Section 13.3.4")

    # Check 7: ST-01 to ST-19 and the "New" rows of Section 11.14.
    new = new_security_tests(spec)
    st = [row for row in rows if family(row["id"]) == "ST"]
    want_ids = [f"ST-{n:02d}" for n in range(1, len(new) + 1)]
    st_ok = [row["id"] for row in st] == want_ids and [row["name"] for row in st] == new
    if not st_ok:
        problems.append("check 7: the ST rows of Section 13.2.12 are not the \"New\" rows of Section 11.14 in the same order: "
                        f"ST {[(row['id'], row['name']) for row in st]}, Section 11.14 {new}")

    counts = [len(v) for v in listed.values() if v]
    summary = [
        f"requirements in Section 1: {len(reqs)} ({sum(r.startswith('FR-') for r in reqs)} FR, {sum(r.startswith('NFR-') for r in reqs)} NFR)",
        f"tests in the catalogue: {len(rows)}",
        f"requirements with one or more tests: {len(counts)} of {len(reqs)}",
        f"requirements with a test at their verification level: {at_level} of {len(reqs)}",
        f"requirements in the matrix, equal to the catalogue: {equal} of {len(reqs)}",
        f"tests per requirement: minimum {min(counts, default=0)}, maximum {max(counts, default=0)}",
        f"kept IDs T1 to T14, V1 to V3, D1 to D4: {'present' if not missing else 'missing ' + ', '.join(missing)}",
        f"new security tests of Section 11.14: {len(new)}, equal to ST-01 to ST-{len(new):02d} in order: {'yes' if st_ok else 'no'}",
        f"requirements with a test due at their milestone or earlier: {due} of {len(reqs)}",
        f"failed checks: {len(problems)}",
    ]
    return problems, summary


def main(argv):
    root = argv[1] if len(argv) > 1 else os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
    problems, summary = check(root)
    for line in summary:
        print(line)
    for text in problems:
        print("PROBLEM: " + text)
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
