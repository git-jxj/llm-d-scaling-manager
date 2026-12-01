package whatif

import (
	"testing"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/itl"
)

// A window of two to four cycles is one block of the default four: every
// resample draws it whole, from its first cycle, so all of them are the same
// draw and the band they give has no width (issue
// llm-d-incubation/llm-d-scaling-manager#558: a decode fleet of more pods
// than the window holds readings fills it in one or two cycles). There is
// nothing to resample there, as with one cycle, and no band.
func TestBootstrapHasNothingToResampleInOneBlock(t *testing.T) {
	value := func(l itl.Model) (float64, bool) { return l.ITLAt(0.6), true }
	for _, n := range []int{2, 3, 4} {
		for _, drawB := range []bool{false, true} {
			for _, tier := range []string{TierOLS, TierPinnedB} {
				got := BootstrapLines(readingsOn(worked, n, 0.2, 0.7, 0.05),
					Refit{Tier: tier, Line: worked, Baseline: worked.B, DrawB: drawB}, DefaultResampling())
				if got.Drawn != 0 || len(got.Lines) != 0 {
					distinct := map[itl.Model]bool{}
					for _, s := range got.Lines {
						distinct[s.Line] = true
					}
					t.Errorf("%d cycles, %s, drawB %v: drew %d, fitted %d (%d distinct lines); want nothing to resample in one block",
						n, tier, drawB, got.Drawn, len(got.Lines), len(distinct))
				}
				if a := BandAnswer(Answer{Value: worked.ITLAt(0.6)}, got, value); a.Band != nil {
					t.Errorf("%d cycles, %s, drawB %v: band %+v from one block", n, tier, drawB, *a.Band)
				}
			}
		}
	}
}

// One cycle past the block, the resamples move: the rule refuses one block,
// not few cycles.
func TestBootstrapResamplesPastOneBlock(t *testing.T) {
	got := BootstrapLines(readingsOn(worked, 5, 0.2, 0.7, 0.05), Refit{Tier: TierOLS, Line: worked, Baseline: worked.B},
		DefaultResampling())
	distinct := map[itl.Model]bool{}
	for _, s := range got.Lines {
		distinct[s.Line] = true
	}
	if got.Drawn != 200 || len(distinct) < 2 {
		t.Errorf("5 cycles: drew %d, %d distinct lines; want 200 drawn and more than one line", got.Drawn, len(distinct))
	}
}
