package main

import (
	"math"
	"testing"
	"time"
)

func samplesAt(minutes []int, remaining []float64, reset time.Time) []paceSample {
	out := make([]paceSample, len(minutes))
	for i, m := range minutes {
		out[i] = paceSample{at: paceT0.Add(time.Duration(m) * time.Minute), remaining: remaining[i], resetAt: reset}
	}
	return out
}

// Finding 9: a flat series at irregular times leaves float residue in the
// centred fit; it must read as no consumption, not as an exhaustion date
// centuries away.
func TestPaceFlatIrregularSamplesHaveNoExhaustAt(t *testing.T) {
	reset := paceT0.Add(48 * time.Hour)
	p := computePace(samplesAt([]int{0, 7, 16}, []float64{0.40, 0.40, 0.40}, reset), 15*time.Minute)
	if p == nil {
		t.Fatal("no pace for a flat window")
	}
	if p.ExhaustAt != "" || p.BurnPerHour != 0 || p.Multiplier != 0 {
		t.Fatalf("flat window pace = %+v, want zero burn and no exhaustAt", p)
	}
}

// Finding 9: a burn too small to publish never projects an exhaustion date,
// and no projection ever wraps into the past.
func TestPaceUnrepresentableHorizonIsOmitted(t *testing.T) {
	reset := paceT0.Add(48 * time.Hour)
	tiny := 1e-9
	p := computePace(samplesAt([]int{0, 10, 20}, []float64{0.9, 0.9 - tiny, 0.9 - 2*tiny}, reset), 15*time.Minute)
	if p == nil || p.ExhaustAt != "" {
		t.Fatalf("pace = %+v, want no exhaustAt for a negligible burn", p)
	}
	if got, ok := projectExhaustion(paceT0, 0.9, 1e-300); ok {
		t.Fatalf("unrepresentable horizon projected to %v", got)
	}
	if got, ok := projectExhaustion(paceT0, 0.5, 0.25); !ok || !got.Equal(paceT0.Add(2*time.Hour)) {
		t.Fatalf("projection = %v ok=%v, want two hours on", got, ok)
	}
	for _, bad := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		if _, ok := projectExhaustion(paceT0, 0.5, bad); ok {
			t.Fatalf("burn %v projected an exhaustion", bad)
		}
	}
}

// Finding 10: a rise of exactly the rounding tolerance is not a reset, even
// though 0.52-0.50 is slightly above 0.02 in binary floating point.
func TestPaceResetToleranceBoundary(t *testing.T) {
	prev := paceSample{at: paceT0, remaining: 0.50}
	if windowReset(prev, paceSample{at: paceT0.Add(time.Minute), remaining: 0.52}) {
		t.Fatal("a rise of exactly 0.02 counted as a reset")
	}
	if !windowReset(prev, paceSample{at: paceT0.Add(time.Minute), remaining: 0.53}) {
		t.Fatal("a rise of 0.03 did not count as a reset")
	}
}

// Finding 10: the burn is the least-squares slope, not the endpoint
// difference: for this series the endpoints give 0.080/h, the fit 0.072/h.
func TestPaceUsesTheLeastSquaresSlope(t *testing.T) {
	reset := paceT0.Add(4 * time.Hour)
	p := computePace(samplesAt([]int{0, 10, 20, 30}, []float64{0.50, 0.47, 0.47, 0.46}, reset), 15*time.Minute)
	if p == nil || math.Abs(p.BurnPerHour-0.072) > 0.0005 {
		t.Fatalf("pace = %+v, want the fitted burnPerHour 0.072", p)
	}
}
