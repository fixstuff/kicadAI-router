package autoroute

import "testing"

func TestFewerViasLosesNothing(t *testing.T) {
	plain := route(t, crossbar(8), Options{})
	few := route(t, crossbar(8), Options{FewerVias: 20})
	if few.Missing > plain.Missing || len(few.Faults) > 0 {
		t.Fatalf("missing %d, was %d; faults %v", few.Missing, plain.Missing, few.Faults)
	}
	if len(few.Vias) > len(plain.Vias) {
		t.Fatalf("%d vias, was %d", len(few.Vias), len(plain.Vias))
	}
}
