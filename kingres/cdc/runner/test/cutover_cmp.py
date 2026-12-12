#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Trial X16 for the runner: compares the rows of a verification read (observe with verify, level checksums) with the rows of the snapshot of the same table,
# value by value (the canonical text must be the same: the snapshot goes through the connector, the verification through the driver).
#   cutover_cmp.py SNAPSHOT.jsonl VERIFY.jsonl TABLE      (TABLE as in the structure frame: the name only, e.g. ty)
import json, re, sys

def norm(v):
    # the cluster side canonises both texts again: a fraction with trailing zeros is the same value
    if isinstance(v, str):
        return re.sub(r"(\.\d*?)0+(?=$|[+ ])", lambda m: m.group(1) if m.group(1) != "." else "", v)
    return v

def frames(path):
    return [json.loads(l) for l in open(path) if l.strip()]

snap, ver, table = frames(sys.argv[1]), frames(sys.argv[2]), sys.argv[3]
cols = None
srows = {}
for f in snap:
    if f["t"] == "structure" and f["table"]["name"] == table:
        cols = [c["name"] for c in f["columns"]]
    if f["t"] == "txn":
        for e in f["events"]:
            if e["op"] in ("r", "c") and e.get("after"):
                srows[e["after"][0]] = e["after"]
vcols = None
vrows = {}
count = None
for f in ver:
    if f["t"] == "count":
        count = f["rows"]
    if f["t"] == "rows":
        for r in f["rows"]:
            vrows[r[0]] = r
    if f["t"] == "error":
        print("ERROR", f)
        sys.exit(2)
bad = 0
known = 0
print("count", count, "snapshot rows", len(srows), "verify rows", len(vrows))
for k in sorted(srows, key=lambda x: int(x) if x.lstrip("-").isdigit() else x):
    s, v = srows[k], vrows.get(k)
    if v is None:
        print("row", k, "missing in the verification")
        bad += 1
        continue
    for i, c in enumerate(cols):
        a, b = s[i], v[i]
        if isinstance(a, dict):
            a = "<unavailable>"
        if a is None and isinstance(b, str) and b.startswith("0000-00-00"):
            known += 1  # a MySQL zero date: the connector sends NULL, the mapper's forward function turns the source text into NULL too
            continue
        if norm(a) != norm(b):
            bad += 1
            print("DIFF id=%s %s: snapshot=%r verify=%r" % (k, c, a, b))
print("differences:", bad, "(zero dates the mapper takes:", known, ")")
sys.exit(1 if bad else 0)
