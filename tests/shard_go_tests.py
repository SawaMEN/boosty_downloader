#!/usr/bin/env python3
"""Partition all top-level Go tests deterministically, without dropping any."""
import re
import sys
from pathlib import Path

if len(sys.argv) != 4:
    sys.exit("usage: shard_go_tests.py LIST SHARD COUNT")
shard, count = map(int, sys.argv[2:])
if not 0 <= shard < count:
    sys.exit("invalid shard")
names = sorted(set(line.strip() for line in Path(sys.argv[1]).read_text().splitlines()
                   if re.fullmatch(r"Test[A-Za-z0-9_]+", line.strip())))
if len(names) < count:
    sys.exit("empty or incomplete test list")
selected = names[shard::count]
print("^(" + "|".join(re.escape(name) for name in selected) + ")$")
