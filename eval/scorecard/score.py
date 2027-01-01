#!/usr/bin/env python3
"""Score dok3search-go against the other engines: score.py dok3.json OTHER.json..."""
import json, sys

KINDS = ["identifier", "error", "natural", "korean", "phrase"]
res = [json.load(open(p, encoding="utf-8")) for p in sys.argv[1:]]
for r in res:
    for k in KINDS:
        r[k] = sum(q["hit"] for q in r["questions"] if q["split"] == "test" and q["kind"] == k)
me, others = res[0], res[1:]
rows = [(k, 10, None) for k in KINDS] + [("keyword_p95_ms", 10, 100), ("phrase_p95_ms", 10, 100), ("update_s", 10, 5), ("index_peak_gb", 10, 0), ("index_s", 5, 0), ("disk_gb", 5, 0)]
print("| 항목 | 배점 | " + " | ".join(r["engine"] for r in res) + " | 점수 |\n|---|---:|" + "---:|" * (len(res) + 1))
total = 0
for key, weight, limit in rows:
    mine, theirs = me[key], [o[key] for o in others]
    if limit is None:
        best = max(theirs)
        got = weight if mine >= best - 1 else weight * mine / best
    else:
        best = min(theirs)
        got = weight if mine <= max(limit, best * 1.2) else weight * best / mine
    total += got
    print(f"| {key} | {weight} | " + " | ".join(str(r[key]) for r in res) + f" | {got:.1f} |")
print(f"| 합계 | 100 |" + " |" * len(res) + f" {total:.1f} |")
