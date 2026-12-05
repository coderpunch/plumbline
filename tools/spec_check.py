#!/usr/bin/env python3
"""Structure checks for docs/specification/.

Run from the repository root:

    python3 tools/spec_check.py

The script reads the files as text. It checks:

1. Each numbered heading is unique, and the numbers under one parent have no gap.
2. Each "Section N.M" reference points to a heading of the specification.
   Each "Renovate spec Section N.M" reference points to a heading of
   docs/reference/renovate-specification/.
3. Each relative markdown link points to a file that exists.
4. Each ID of the families EE, U, ADR, TM, CHK, TC, TB, RISK, CO, I and E has a
   table row or a heading that defines it. The families with a fixed range in
   README.md have no ID out of that range and no ID without a mention.
5. Each FR and NFR has exactly one row in 01-requirements.md and a mention in
   13-testing-milestones.md. No other file cites an FR or NFR that does not exist.
6. Each test ID that a file cites has a row in 13-testing-milestones.md.
7. Each "##" subsection ends with one "Sources:" line.
8. The treatment counts of Appendix A (Section A.1) and of Section 1.6 are equal
   to the counts of the rows of Section A.2.

9. Each of the 35 rows of the operation table of Section 7.3.1 agrees with
   third_party/mend/openapi-enterprise.yaml: method, path, operation ID and the
   line of the method. Each file of third_party/mend/ has the SHA-256 that the
   file SOURCE gives.
10. Each backticked configuration key of the sections in CONFIG_SECTIONS that a
   file cites (for example `schedulers.spread`) is a key of a table of
   09-configuration.md (Section 9.2), or the prefix of such a key.

The exit code is 0 if no check fails, and 1 if a check fails.
"""
import collections
import hashlib
import os
import re
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SPEC = os.path.join(ROOT, "docs", "specification")
REF = os.path.join(ROOT, "docs", "reference", "renovate-specification")
MEND = os.path.join(ROOT, "third_party", "mend")

problems = []


def problem(text):
    problems.append(text)


def load(directory):
    files = {}
    for name in sorted(os.listdir(directory)):
        if name.endswith(".md"):
            with open(os.path.join(directory, name), encoding="utf-8") as handle:
                files[name] = handle.read()
    return files


def lines_outside_fences(text):
    fence = False
    for number, line in enumerate(text.split("\n"), 1):
        if line.startswith("```"):
            fence = not fence
            continue
        if not fence:
            yield number, line


def headings(files):
    found = collections.defaultdict(list)
    for name, text in files.items():
        for number, line in lines_outside_fences(text):
            match = re.match(r"^#+\s+((?:\d+|[A-Z])(?:\.\d+)*)\.?\s+\S", line)
            if match:
                found[match.group(1)].append(f"{name}:{number}")
    return found


def check_headings(found, label):
    for number, places in found.items():
        if len(places) > 1:
            problem(f"{label}: heading {number} occurs more than once: {places}")
    children = collections.defaultdict(list)
    for number in found:
        parent, _, last = number.rpartition(".")
        if parent and last.isdigit():
            children[parent].append(int(last))
    for parent, numbers in children.items():
        numbers.sort()
        if numbers != list(range(1, len(numbers) + 1)):
            problem(f"{label}: the headings under {parent} have a gap: {numbers}")


def check_references(spec, spec_headings, ref_headings):
    pattern = re.compile(r"(Renovate spec |Spec )?\bSections? ((?:\d+|[AB])(?:\.\d+)*)")
    chain = re.compile(r"Renovate spec Sections? (?:(?:\d+|[A-C])(?:\.\d+)*(?:, | and | to )(?:Sections? )?)+$")
    for name, text in spec.items():
        for number, line in enumerate(text.split("\n"), 1):
            for match in pattern.finditer(line):
                target = match.group(2)
                external = bool(match.group(1))
                table = ref_headings if external else spec_headings
                if target in table:
                    continue
                # "Renovate spec Section 5.10, Section 6.14" continues the external list.
                before = line[: match.start(2)]
                before = re.sub(r"Sections? $", "", before) if not external else before
                if not external and chain.search(before) and target in ref_headings:
                    continue
                kind = "Renovate spec Section" if external else "Section"
                problem(f"{name}:{number}: {kind} {target} does not exist")


def check_links(spec):
    for name, text in spec.items():
        for number, line in enumerate(text.split("\n"), 1):
            for match in re.finditer(r"\]\(([^)\s]+)\)", line):
                url = match.group(1)
                if url.startswith(("http://", "https://", "mailto:")):
                    continue
                path = url.partition("#")[0]
                if path and not os.path.exists(os.path.normpath(os.path.join(SPEC, path))):
                    problem(f"{name}:{number}: the link target {url} does not exist")


def readme_range(readme, prefix, default):
    match = re.search(rf"^\| {prefix}-0*(\d+) to {prefix}-0*(\d+) \|", readme, flags=re.M)
    if match:
        return range(int(match.group(1)), int(match.group(2)) + 1)
    return default


def check_id_families(spec):
    readme = spec["README.md"]
    tb = re.search(r"^\| TB-1 to TB-(\d+) \|", readme, flags=re.M)
    families = {
        "EE": (r"EE-(\d{3})\b", readme_range(readme, "EE", None), "EE-%03d"),
        "U": (r"(?<![A-Z])U-(\d{2})\b", readme_range(readme, "U", None), "U-%02d"),
        "ADR": (r"ADR-(\d{3})\b", readme_range(readme, "ADR", None), "ADR-%03d"),
        "TM": (r"TM-(\d{2})\b", readme_range(readme, "TM", None), "TM-%02d"),
        "CHK": (r"CHK-(\d{2})\b", readme_range(readme, "CHK", None), "CHK-%02d"),
        "TC": (r"(?<![A-Z])TC-(\d{2})\b", readme_range(readme, "TC", None), "TC-%02d"),
        "TB": (r"TB-(\d{1,2})\b", range(1, int(tb.group(1)) + 1) if tb else None, "TB-%d"),
        "RISK": (r"RISK-(\d{2})\b", None, "RISK-%02d"),
        "CO": (r"(?<![A-Z])CO-(\d{2})\b", None, "CO-%02d"),
        "I": (r"(?<![A-Z])I-(\d{2})\b", None, "I-%02d"),
        "E": (r"(?<![A-Z])E-(\d{2})\b", None, "E-%02d"),
    }
    for family, (regex, id_range, form) in families.items():
        bare = regex.replace(r"(?<![A-Z])", "")
        cited = set()
        defined = set()
        for name, text in spec.items():
            for line in text.split("\n"):
                for match in re.finditer(regex, line):
                    cited.add(int(match.group(1)))
                match = re.match(r"^\|\s*\**`?" + bare, line) or re.match(r"^#+ .*?" + bare, line)
                if match:
                    defined.add(int(match.group(1)))
        for number in sorted(cited - defined):
            problem(f"{family}: {form % number} is cited, but no table row or heading defines it")
        if id_range is not None:
            for number in id_range:
                if number not in cited:
                    problem(f"{family}: {form % number} is in the range of README.md, but no file mentions it")
            for number in sorted(cited):
                if number not in id_range:
                    problem(f"{family}: {form % number} is out of the range that README.md gives")


def check_requirements(spec):
    pattern = re.compile(r"\b(N?FR-[A-Z0-9]+-\d{3})\b")
    cited = collections.defaultdict(set)
    rows = collections.Counter()
    for name, text in spec.items():
        for line in text.split("\n"):
            for match in pattern.finditer(line):
                cited[match.group(1)].add(name)
            match = re.match(r"^\|\s*(N?FR-[A-Z0-9]+-\d{3})\s*\|", line)
            if match and name == "01-requirements.md":
                rows[match.group(1)] += 1
    for identifier in sorted(cited):
        if identifier not in rows:
            problem(f"{identifier} is cited in {sorted(cited[identifier])}, but 01-requirements.md does not define it")
    for identifier, count in sorted(rows.items()):
        if count > 1:
            problem(f"{identifier} has {count} rows in 01-requirements.md")
        if "13-testing-milestones.md" not in cited[identifier]:
            problem(f"{identifier} has no mention in 13-testing-milestones.md")
    return rows


def check_tests(spec):
    form = r"(?:SP|UT|IT|KT|CT|ET|MT|XT|ST|DT|IN)-\d{2}[a-z]?|T\d{1,2}|V[1-3]|D[1-4]"
    cite = re.compile(r"(?<![A-Za-z0-9-])(" + form + r")(?![A-Za-z0-9])")
    cited = collections.defaultdict(set)
    defined = set()
    for name, text in spec.items():
        for line in text.split("\n"):
            for match in cite.finditer(line):
                cited[match.group(1)].add(name)
            match = re.match(r"^\|\s*(" + form + r")\s*\|", line)
            if match and name == "13-testing-milestones.md":
                defined.add(match.group(1))
    for identifier in sorted(cited):
        if identifier not in defined:
            problem(f"test {identifier} is cited in {sorted(cited[identifier])}, but 13-testing-milestones.md has no row for it")
    return defined


def check_sources(spec):
    for name, text in spec.items():
        clean = re.sub(r"```.*?```", "", text, flags=re.S)
        for block in re.split(r"^## ", clean, flags=re.M)[1:]:
            title = block.split("\n", 1)[0]
            lines = [line for line in block.strip().split("\n") if line.strip()]
            if not lines[-1].startswith("Sources:"):
                problem(f"{name}: the subsection '{title}' does not end with a 'Sources:' line")


def check_parity_counts(spec):
    appendix = spec["appendix-a-ee-parity.md"]
    counts = collections.Counter()
    for match in re.finditer(r"^\| EE-\d{3} \|(.*)$", appendix, flags=re.M):
        cells = [cell.strip() for cell in match.group(1).split("|")]
        if len(cells) >= 8:
            counts[(cells[2], cells[1])] += 1
    for treatment in ("covered", "partial", "substitute", "pass-through", "not covered", "not applicable"):
        a, b, c = (counts[(treatment, cls)] for cls in "ABC")
        row = f"| {treatment} | {a} | {b} | {c} | {a + b + c} |"
        if row not in appendix:
            problem(f"appendix-a-ee-parity.md: Section A.1 does not have the row '{row}'")
        if treatment != "not applicable":
            row = f"| {treatment} | {a} | {b} |"
            if row not in spec["01-requirements.md"]:
                problem(f"01-requirements.md: Section 1.6 does not have the row '{row}'")
    return counts


def check_mend_copies(spec):
    source = os.path.join(MEND, "SOURCE")
    if not os.path.exists(source):
        problem("third_party/mend/SOURCE does not exist")
        return 0
    with open(source, encoding="utf-8") as handle:
        for line in handle:
            match = re.match(r"^([0-9a-f]{64})  (\S+)  \S+$", line.strip())
            if not match:
                continue
            path = os.path.join(MEND, match.group(2))
            if not os.path.exists(path):
                problem(f"third_party/mend/{match.group(2)} does not exist")
                continue
            with open(path, "rb") as copy:
                if hashlib.sha256(copy.read()).hexdigest() != match.group(1):
                    problem(f"third_party/mend/{match.group(2)} does not have the SHA-256 of SOURCE")
    # Operations of the OpenAPI file: (method, path) -> (line of the method, operation ID).
    operations = {}
    path = method = None
    in_paths = False
    with open(os.path.join(MEND, "openapi-enterprise.yaml"), encoding="utf-8") as handle:
        for number, line in enumerate(handle.read().split("\n"), 1):
            if line.startswith("paths:"):
                in_paths = True
                continue
            if in_paths and re.match(r"^\S", line):
                in_paths = False
            if not in_paths:
                continue
            match = re.match(r"""^  ['"]?(/[^'":]*)['"]?:\s*$""", line)
            if match:
                path, method = match.group(1), None
                continue
            match = re.match(r"^    (get|post|put|delete|patch):\s*$", line)
            if match and path:
                method = (match.group(1).upper(), path)
                operations[method] = [number, None]
                continue
            match = re.match(r"^      operationId:\s*(\S+)", line)
            if match and method:
                operations[method][1] = match.group(1)
    text = spec["07-api-reporting-events.md"]
    start = text.find("### 7.3.1")
    end = text.find("### 7.3.2")
    seen = set()
    for line in text[start:end].split("\n"):
        if not re.match(r"^\| \d+ \|", line):
            continue
        cells = [cell.strip() for cell in line.strip().strip("|").split("|")]
        match = re.match(r"^`(GET|POST|PUT|DELETE|PATCH) (\S+)`$", cells[1])
        cited = re.search(r"OA:L(\d+)", line)
        if not match or not cited:
            problem(f"Section 7.3.1: row {cells[0]} has no operation or no OA line")
            continue
        key = (match.group(1), match.group(2))
        seen.add(key)
        if key not in operations:
            problem(f"Section 7.3.1: {key[0]} {key[1]} is not an operation of the OpenAPI copy")
            continue
        line_number, operation_id = operations[key]
        if int(cited.group(1)) != line_number:
            problem(f"Section 7.3.1: {key[0]} {key[1]} cites OA:L{cited.group(1)}, but the copy has it at L{line_number}")
        if cells[2].strip("`") != operation_id:
            problem(f"Section 7.3.1: {key[0]} {key[1]} names {cells[2]}, but the copy has {operation_id}")
    for key in sorted(set(operations) - seen):
        problem(f"Section 7.3.1 has no row for {key[0]} {key[1]} of the OpenAPI copy")
    return len(operations)


# The top-level configuration sections whose dotted names in backticks are
# always configuration keys. Other sections share their first word with chart
# values, audit actions or Go names (for example `api.secretMounts.s3`,
# `depot.purge`, `platform.LinkBuilder`), so the check leaves them out.
CONFIG_SECTIONS = ("database", "logStore", "rateLimits", "rbac", "retention", "schedulers", "server", "ui")


def check_config_keys(spec):
    keys = set()
    for _, line in lines_outside_fences(spec["09-configuration.md"]):
        match = re.match(r"^\|\s*`([A-Za-z][^`]*)`\s*\|", line)
        if match:
            keys.add(match.group(1))
    pattern = re.compile(r"`((?:%s)(?:\.[A-Za-z0-9]+)+)`" % "|".join(CONFIG_SECTIONS))
    for name, text in spec.items():
        for number, line in lines_outside_fences(text):
            for key in pattern.findall(line):
                if key.endswith(".md"):
                    continue  # a file name such as `rbac.md`, not a key
                if key not in keys and not any(k.startswith(key + ".") for k in keys):
                    problem(f"{name}:{number}: `{key}` is not a configuration key of Section 9.2")
    return len(keys)


def main():
    spec = load(SPEC)
    ref = load(REF)
    spec_headings = headings(spec)
    ref_headings = headings(ref)
    check_headings(spec_headings, "specification")
    check_headings(ref_headings, "reference")
    check_references(spec, spec_headings, ref_headings)
    check_links(spec)
    check_id_families(spec)
    requirements = check_requirements(spec)
    tests = check_tests(spec)
    check_sources(spec)
    counts = check_parity_counts(spec)
    operations = check_mend_copies(spec)
    config_keys = check_config_keys(spec)
    print(f"files: {len(spec)}; numbered headings: {len(spec_headings)}; "
          f"requirements: {len(requirements)}; tests: {len(tests)}; EE rows: {sum(counts.values())}; "
          f"OpenAPI operations: {operations}; configuration keys: {config_keys}")
    for text in problems:
        print("PROBLEM:", text)
    print(f"{len(problems)} problem(s)")
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
