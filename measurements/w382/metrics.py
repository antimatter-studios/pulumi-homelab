#!/usr/bin/env python3
"""Summarise a provider log of 'HH:MM:SS.mmm update NAME start|end' lines.

Prints number of updates, maximum number of updates active at once, the span from
first start to last end, and the largest gap with no update active.
"""
import re, sys

def secs(hms):
    h, m, s = hms.split(':')
    return int(h) * 3600 + int(m) * 60 + float(s)

for path in sys.argv[1:]:
    events = []
    for line in open(path, errors='replace'):
        m = re.match(r'(\d\d:\d\d:\d\d\.\d+) update (\S+) (start|end)', line)
        if m:
            events.append((secs(m.group(1)), m.group(3)))
    events.sort()
    cur = mx = 0
    last = None
    maxgap = 0.0
    gap_start = None
    for t, kind in events:
        if kind == 'start' and cur == 0 and last is not None:
            if t - last > maxgap:
                maxgap = t - last
                gap_start = last
        cur += 1 if kind == 'start' else -1
        mx = max(mx, cur)
        last = t
    starts = [t for t, k in events if k == 'start']
    ends = [t for t, k in events if k == 'end']
    n = len(starts)
    print(f"{path}: updates={n} max_concurrent={mx} "
          f"start_spread={max(starts)-min(starts) if starts else 0:.3f}s "
          f"first_to_last_end={max(ends)-min(starts) if starts else 0:.3f}s "
          f"max_idle_gap={maxgap:.3f}s at {gap_start}")
