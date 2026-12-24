# kicadAI-router

An autorouter for KiCad boards. It routes a `.kicad_pcb` file directly, so KiCad
does not have to be running, and it needs nothing but Go's standard library.

    go build -o autoroute ./cmd/autoroute
    ./autoroute -rip '*' -o routed.kicad_pcb board.kicad_pcb

**Refill the zones afterwards** (press B in KiCad). Stored fills were poured round
the old tracks, so the output file leaves them out.

The exit code is 3 if the router's own check finds a rule breach in its result.

Net classes and minimums come from the `.kicad_pro` beside the board. Tracks
already on the board are kept and connected to; `-rip PATTERN` removes the ones
you want redone (never locked ones), `-skip PATTERN` neither rips nor routes a net. So the order of work is:
place, route the critical nets by hand, then run this for the rest.

| Option | Use |
|---|---|
| `-plane LAYER` | Say which layers are planes (default: worked out from the pours) |
| `-plane-tracks N` | Allow tracks on plane layers at N times extra cost (default: never) |
| `-limit 90s` | Stop improving after this long; the result is still legal |
| `-width`, `-clear`, `-via D/H` | Override the default class (`-via`: every class) |
| `-via-cost MM` | How much detour a via is worth (default 2) |
| `-fewer-vias MM` | Once everything is connected, reroute to lose signal vias, each worth this many mm of track. A connection is never given up for it. Vias down to a plane are left alone. Default 0: no such pass |
| `-pour-cost MM` | How much detour is worth it to stay out of another net's small pour on a signal layer (default 5, 0 = none) |
| `-pad-gap MM` | Least gap between a via's hole and any surface pad, so solder cannot run down the hole. Default 0: the hole only stays out of small pads |
| `-max-length PATTERN=MM` | Most track each net matching the pattern may have, such as `'RAM_D*=20'` (repeatable) |
| `-replay FILE` | Save the run so you can watch it: an `.html` page with every trace going down and being ripped up, or a `.json` file with the same data. Routing is not affected |
| `-pitch MM` | Lattice spacing (default 0.1) |

### Length limits

Limits come from `-max-length` and from the `.kicad_dru` beside the board. Only
rules with `(constraint length (max ...))` are read, and only with no condition or
one of these, wildcards allowed: `A.NetName == '...'`, `A.NetClass == '...'`,
`A.hasNetclass('...')`. A note says which length rules were left out. The last
limit that fits a net counts, and the command line comes after the file.

A net's length is that of all its tracks on all layers, those already on the board
included. Every branch counts, not just the way between two pads. **Vias count as
nothing.** KiCad's DRC does add their height, about 1.5 mm for each via through a
1.6 mm board, so a net within its limit here can still fail a length rule there:
set the limit lower by that much for each via you expect.

Nets over their limit at the end are reported as a warning and under
`over_length` in the `-json` summary, which also has `net_lengths`. The exit code
does not change.

## How it works

`internal/pcbfile` reads the board; `internal/autoroute` routes it.

- **Grid with exact clearances.** Each kind of copper (a track of each width, a
  via of each size) has its own map of where its centre may go, computed from
  true distances. Widths and clearances can therefore differ by net.
- **Negotiation.** Nets may share space at a price that rises each round, and
  places that keep being fought over stay dear. When it circles, the nets in the
  way are made to move too.
- **A coarse map of the crowding** steers each search around busy areas.
- **Legalising.** Whatever is still in conflict is removed and retried with
  other copper as walls. What cannot be placed is reported, never drawn wrong.
- **Polishing** reroutes each net with the rest fixed.
- **Nets over their length limit** are routed again, paying less for vias and for
  sharing with others each time, so that the others make way. A try that costs a
  connection, or brings no gain, is undone.
- **Planes are judged as poured**, not as drawn: clearances, keepouts, pads the
  zone does not join, thin strips and islands are worked out, and whatever the
  pour turns out not to reach is joined by track.
- **Small pours on signal layers are gone round.** A pour counts as small when its
  net's pours on that layer add up to less than a quarter of the board; a bigger
  one, such as a ground flood, is there to fill what the tracks leave. Entering a
  small one costs a detour of `-pour-cost`. If one still ends up in more pieces
  than before (counting pieces with a pad or an existing via of its net), the nets
  that cut it are routed again with the pour as a wall. If that fails, or would
  cost a connection, the cut stays and is reported as a warning and under
  `cut_pours` in the `-json` summary; the exit code does not change.
- **`Check`** then proof-reads the result from geometry alone: clearances,
  drills, board edge, keepouts, and that each net really is connected. Anything it prints
  as `RULE BREACH` is a bug in the router.

The same input always gives the same routes unless `-limit` cuts it short.

## What it does not do

Differential pairs, blind vias, and `.kicad_dru` custom rules other than maximum
lengths. It does not match lengths: there is no minimum, no skew between nets, and
it never adds a meander to make a track longer.
Pours on signal layers are not counted as connections: their nets get tracks of
the class width. Small ones are kept in one piece where possible, but may still be
narrowed, and nothing works out how much current is left to them; big ones may be
cut up freely. Route high-current nets by hand. Text and other drawings on copper are avoided as whole boxes.

## Testing a change

    go test ./...

`Check` sees the board as the loader read it, so it cannot notice something the
loader missed. KiCad's DRC is the judge:

    scripts/routebench.py -w DIR board.kicad_pcb ...

`routebench.py` strips real boards, reroutes them, and compares KiCad's DRC
result with the designer's own layout.

## License

GPL-3.0-or-later. See [LICENSE](LICENSE).

It works beside any KiCad; [kiCadAI](https://github.com/fixstuff/kiCadAI) is a KiCad
fork that AI assistants can drive. This project is not affiliated with or
endorsed by the KiCad project.
