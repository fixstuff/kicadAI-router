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
| `-pour-cost MM` | How much detour is worth it to stay out of another net's small pour on a signal layer (default 5, 0 = none) |
| `-pitch MM` | Lattice spacing (default 0.1) |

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

Differential pairs, length matching, blind vias, and `.kicad_dru` custom rules.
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
