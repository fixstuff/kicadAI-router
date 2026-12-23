#!/usr/bin/env python3
"""Strip real boards, reroute them, and let KiCad's DRC judge.

routebench.py [-a "extra autoroute args"] [-t seconds] [-w workdir] board...

Violations are counted against the same board with its routing stripped, so
faults the board already had are not charged to the router. "human" is the
board as its designer left it.
"""
import argparse, json, os, shutil, subprocess, sys
from collections import Counter
ap = argparse.ArgumentParser()
ap.add_argument('-a', default=''); ap.add_argument('-t', type=int, default=900)
ap.add_argument('-w', default='/tmp/routebench'); ap.add_argument('--no-human', action='store_true')
ap.add_argument('-v', action='store_true'); ap.add_argument('boards', nargs='+')
o = ap.parse_args()
here = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
exe = os.path.join(o.w, 'autoroute'); os.makedirs(o.w, exist_ok=True)
subprocess.run(['go', 'build', '-o', exe, './cmd/autoroute'], cwd=here, check=True)
COSMETIC = {'lib_footprint_issues', 'lib_footprint_mismatch', 'silk_overlap', 'silk_over_copper', 'silk_edge_clearance',
            'text_height', 'text_thickness', 'track_not_centered_on_via', 'missing_tuning_profile'}

def drc(pcb):
    rep = pcb + '.json'
    subprocess.run(['kicad-cli', 'pcb', 'drc', '--format', 'json', '--severity-all', '--all-track-errors',
                    '--refill-zones', '-o', rep, pcb], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    d = json.load(open(rep))
    return Counter(v['type'] for v in d['violations'] if v['type'] not in COSMETIC), len(d['unconnected_items'])

def human(pcb):
    s = open(pcb).read(); import re, math
    L = sum(math.hypot(float(a) - float(c), float(b) - float(d)) for a, b, c, d in
            re.findall(r'\(segment\s+\(start ([-\d.]+) ([-\d.]+)\)\s+\(end ([-\d.]+) ([-\d.]+)\)', s))
    return len(re.findall(r'^\s*\(via$|^\s*\(via ', s, re.M)), L

print(f"{'board':28}{'conns':>6}{'miss':>6}{'DRCunc':>7}{'(hum)':>6}{'viol':>6}{'(hum)':>6}{'vias':>6}{'(hum)':>6}{'mm':>8}{'(hum)':>8}{'iter':>5}{'sec':>7}")
for b in o.boards:
    name = os.path.basename(b)[:-10]; d = os.path.join(o.w, name.replace(' ', '_')); os.makedirs(d, exist_ok=True)
    f = {k: os.path.join(d, k + '.kicad_pcb') for k in ('human', 'strip', 'routed')}
    for k in f.values():
        for ext in ('pro', 'dru'):
            if os.path.exists(b[:-3] + ext): shutil.copy(b[:-3] + ext, k[:-3] + ext)
    shutil.copy(b, f['human'])
    subprocess.run([exe, '-strip', '-rip', '*', '-o', f['strip'], f['human']], stderr=subprocess.DEVNULL, check=True)
    try:
        with open(os.path.join(d, 'log'), 'w') as log:  # kept even when the run is cut off
            r = subprocess.run([exe, '-json', *o.a.split(), '-rip', '*', '-o', f['routed'], f['human']],
                               stdout=subprocess.PIPE, stderr=log, text=True, timeout=o.t)
    except subprocess.TimeoutExpired:
        print(f"{name[:27]:28} gave up after {o.t} s"); continue
    if r.returncode not in (0, 3): print(f"{name[:27]:28} FAILED", open(os.path.join(d, 'log')).read()[-600:]); continue
    j = json.loads(r.stdout)
    base, _ = drc(f['strip']); v, unc = drc(f['routed'])
    new = v - base
    hv, hunc = (Counter(), 0) if o.no_human else drc(f['human'])
    hn = hv - base; hvia, hl = human(f['human'])
    print(f"{name[:27]:28}{j['connections']:6}{j['missing']:6}{unc:7}{hunc:6}{sum(new.values()):6}{sum(hn.values()):6}{j['vias']:6}{hvia:6}{j['length']:8.0f}{hl:8.0f}{j['iterations']:5}{j['seconds']:7.1f}", flush=True)
    if j.get('faults'): print(f"     {j['faults']} RULE BREACHES, see {d}/log")
    if o.v and new: print('    ', dict(new))
