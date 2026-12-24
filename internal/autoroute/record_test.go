package autoroute

import (
	"reflect"
	"testing"
)

// A recording must not change the result, and playing it back must end with
// exactly the copper the router ended with.
func TestRecordingIsTrueAndHarmless(t *testing.T) {
	plain := route(t, crossbar(8), Options{})
	rec := &Recording{}
	b := crossbar(8)
	res := route(t, b, Options{Record: rec})
	if !reflect.DeepEqual(plain.Tracks, res.Tracks) || !reflect.DeepEqual(plain.Vias, res.Vias) {
		t.Fatal("recording changed the routing")
	}
	live := map[int]bool{}
	rips := 0
	for i, e := range rec.Events {
		switch e.Kind {
		case EvLay:
			if live[e.Trace] {
				t.Fatalf("event %d lays trace %d twice", i, e.Trace)
			}
			live[e.Trace] = true
		case EvRip:
			if !live[e.Trace] {
				t.Fatalf("event %d rips trace %d, which is not there", i, e.Trace)
			}
			delete(live, e.Trace)
			rips++
		}
	}
	if len(live) != res.Connections-res.Missing || rips == 0 {
		t.Fatalf("%d traces left and %d ripped up, for %d connections made", len(live), rips, res.Connections-res.Missing)
	}
	for _, tr := range res.Tracks {
		on := false
		for id := range live {
			p := rec.Traces[id].Pts
			for i := 1; i < len(p); i++ {
				on = on || rec.Traces[id].Net == tr.Net && p[i].Layer == tr.Layer && p[i-1].Layer == tr.Layer &&
					segDist(tr.A, p[i-1].Pt, p[i].Pt) < 1e-6 && segDist(tr.B, p[i-1].Pt, p[i].Pt) < 1e-6
			}
		}
		if !on {
			t.Fatalf("track %v is not in the replay", tr)
		}
	}
}
