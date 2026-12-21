#!/usr/bin/env python3
"""Parse every workflow file with a real YAML parser.

GitHub rejects the whole workflow when a plain scalar contains ": " — for
example `- name: smoke test (real JHP runtime: fpm + in-process)` reads as a
nested mapping. The file still looks fine in an editor and `grep` will not tell
you, so run this before pushing:

    python3 scripts/check-workflows.py

Exits non-zero on the first file that does not parse, and lists the steps it
found so a misplaced `run:` block is visible too.
"""

from __future__ import print_function

import glob
import sys

try:
    import yaml
except ImportError:  # pragma: no cover - developer machine only
    sys.stderr.write("pyyaml is required: python3 -m pip install pyyaml\n")
    sys.exit(2)


def check(path):
    with open(path, encoding="utf-8") as handle:
        try:
            doc = yaml.safe_load(handle)
        except yaml.YAMLError as error:
            print("FAIL %s" % path, file=sys.stderr)
            print(error, file=sys.stderr)
            raise SystemExit(1)
    print("ok   %s" % path)
    for job_name, job in (doc.get("jobs") or {}).items():
        steps = job.get("steps") or []
        print("     job %s: %d steps" % (job_name, len(steps)))
        for index, step in enumerate(steps, 1):
            label = step.get("name") or step.get("uses") or "(unnamed)"
            kind = "uses" if "uses" in step else "run"
            if kind == "run" and not isinstance(step.get("run"), str):
                raise SystemExit("%s: step %d (%s) has no run script" % (path, index, label))
            print("       %2d. [%s] %s" % (index, kind, label))


def main(argv):
    paths = argv[1:] or sorted(
        glob.glob(".github/workflows/*.yaml") + glob.glob(".github/workflows/*.yml")
    )
    if not paths:
        print("no workflow files found", file=sys.stderr)
        return 1
    for path in paths:
        check(path)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
