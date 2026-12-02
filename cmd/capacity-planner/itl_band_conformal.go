package main

import "github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"

// calibrateTPOT widens r's ITL band, a TPOT of percentile q (0 the mean)
// priced on pv's line, by the row the shared envelope calibrates for pv's
// class (whatif.Envelope.CalibrateITLBand; saturation.SwitchITLBandConformal).
// With the switch off (no class read), or for a refusal, r is unchanged.
func (pv pricedVariant) calibrateTPOT(r whatif.Result, q float64) whatif.Result {
	a, ok := r.(whatif.Answer)
	if !ok || pv.bandClass == nil {
		return r
	}
	return whatif.DefaultEnvelope().CalibrateITLBand(a, whatif.StatisticName(q), pv.bandClass)
}

// targetPercentile is the percentile a question's TPOT target asks, 0 with
// none.
func targetPercentile(query whatif.ReplicasQuery) float64 {
	if query.PercentileTarget == nil {
		return 0
	}
	return query.PercentileTarget.Percentile
}
