package itl

import (
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// BusiestRatioRows is how many rows a variant's busiest/mean rank fill ratio
// is the median of (BusiestRatios): one row a replica a cycle, so an hour of
// one replica at the default 15 s cycle, 7.5 minutes of eight.
const BusiestRatioRows = 240

// BusiestRatios keeps each variant's latest busiest/mean rank fill ratios
// (domain.ReplicaMetrics.BusiestRankFillRatio), at most BusiestRatioRows of
// them, from rows whose busiest rank fills at least the band's bottom, and
// reads the variant's ratio as their median (Ratio). The capacity planner's
// replay prices a decode line read at its busiest rank on it, and so does
// the saturation analyzer, so the two divide a replica's KV by one ratio.
//
// A row under the band's bottom is not kept: at a light load one rank can
// hold the only few sequences, and the ratio of a near-empty pod reads the
// data-parallel size, which says nothing of the spread at the fills a
// replica is priced at.
//
// The zero value is empty and ready to use. Not safe for concurrent use: the
// owner serialises access.
type BusiestRatios struct {
	ratios map[string][]float64
}

// Note keeps rm's busiest/mean ratio where it was read and its busiest rank
// fills at least bottom (domain.ReplicaMetrics.BusiestRankKvUsage: the
// filter reads the rank that sets the pod's step, as the band's bottom
// counts load). The caller picks the rows: those of a variant whose line is
// read at its busiest rank.
func (b *BusiestRatios) Note(rm domain.ReplicaMetrics, bottom float64) {
	r, ok := rm.BusiestRankFillRatio()
	if !ok || !(rm.BusiestRankKvUsage() >= bottom) {
		return
	}
	if b.ratios == nil {
		b.ratios = map[string][]float64{}
	}
	b.ratios[rm.VariantName] = append(b.ratios[rm.VariantName], r)
	if n := len(b.ratios[rm.VariantName]); n > BusiestRatioRows {
		b.ratios[rm.VariantName] = slices.Clone(b.ratios[rm.VariantName][n-BusiestRatioRows:])
	}
}

// Ratio is the median of the variant's kept ratios, 0 with none.
func (b *BusiestRatios) Ratio(variant string) float64 {
	rs := b.ratios[variant]
	if len(rs) == 0 {
		return 0
	}
	s := slices.Sorted(slices.Values(rs))
	if n := len(s); n%2 == 1 {
		return s[n/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// Len is how many ratios the variant has kept.
func (b *BusiestRatios) Len(variant string) int {
	return len(b.ratios[variant])
}
