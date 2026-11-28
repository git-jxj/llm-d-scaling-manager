package saturation

import "time"

// What the analyzers observed, as the controller and the capacity planner
// will share it: the evidence half of docs/proposals/shared-evidence-per-consumer-estimates.md
// (issue llm-d-incubation/llm-d-scaling-manager#169).
//
// LearnedState (learned_snapshot.go) holds the controller's ESTIMATES: k2's
// lower bounds, the held slopes and floor B, the busy-share bound's held
// figure. They carry the controller's loss -- low on purpose where it can
// watch the fleet and correct -- and the planner, which cannot watch, needs
// unbiased figures instead. The types below hold what both are made from:
// readings, their clocks, their settle flags and the engine arguments they
// were read under. Never a fitted value.
//
// Nothing reads or writes these types yet. They are the first migration step
// of the proposal: the shape of the evidence, defined beside the snapshot so
// that the two can be compared field by field, with no change to what the
// controller learns, exports or restores. A later step fills them from the
// analyzers' windows and writes them as their own document,
// LearnedEvidenceVersion, beside the snapshot's, which stays byte-identical.
//
// Two rules carry over from the snapshot unchanged. A restore never makes a
// reading younger: every reading keeps its own clock. And a reading is tied
// to the engine arguments it was read under (Args), as the k2 and throughput
// windows are (window_args.go).

// LearnedEvidenceVersion is the document the evidence will be stored under,
// beside the snapshot's own; a controller that does not know it ignores it.
const LearnedEvidenceVersion = "v2"

// LearnedEvidence is the analyzers' evidence in a form that survives a
// process, keyed by the analyzer's own keys, as LearnedState is.
type LearnedEvidence struct {
	// ITL is each ITL window key's window: the readings the line is fitted
	// from (itl.Tracker), which a restart loses today.
	ITL map[string]ITLEvidence `json:"itl,omitempty"`
	// BelowBand is, keyed alike, the readings below the band floor B is read
	// from under SwitchITLBaselineFromFloor (itl/below_band.go).
	BelowBand map[string][]BelowBandReading `json:"belowBand,omitempty"`
	// K2 is each k2 key's admitted readings with their clocks, and the first
	// reading held for confirmation (k2_confirm.go).
	K2 map[string]K2Evidence `json:"k2,omitempty"`
	// Exposure is, keyed like K2, the highest fill each settle period served
	// without saturating: the evidence that a k2 is likely above that fill,
	// which nothing records today.
	Exposure map[string][]ExposureReading `json:"exposure,omitempty"`
	// Mu is each throughput window key's saturated service-rate readings.
	Mu map[string][]MuReading `json:"mu,omitempty"`
	// PrefillShares is, keyed namespace/model/variant, a prefill variant's f
	// raw shares cycle by cycle (prefill.RawShare), the readings f is made
	// from.
	PrefillShares map[string][]ShareReading `json:"prefillShares,omitempty"`
	// Config and Args are the engine configuration each variant ran at
	// export, with and without the image, keyed namespace/variant, as in
	// LearnedState.
	Config map[string]string `json:"config,omitempty"`
	Args   map[string]string `json:"args,omitempty"`
	// VariantSeenAt is when each key was last seen, as in LearnedState.
	VariantSeenAt map[string]time.Time `json:"variantSeenAt,omitempty"`
}

// ITLEvidence is one ITL window: its readings, and the engine arguments they
// were read under.
type ITLEvidence struct {
	Readings []ITLReading `json:"readings,omitempty"`
	Args     string       `json:"args,omitempty"`
}

// ITLReading is one replica's (k, ITL) reading.
type ITLReading struct {
	At time.Time `json:"at"`
	// K is the fill the reading paired with its ITL, and ITLSec the mean ITL
	// in seconds per token.
	K      float64 `json:"k"`
	ITLSec float64 `json:"itlSec"`
	// Settling says the replica was inside its settle when it was read: a
	// tag, not a drop, so each consumer applies its own admission.
	Settling bool `json:"settling,omitempty"`
	// PerToken says the ITL was read per token on an engine whose step
	// emits more than one (itl_per_token.go), not from the step time.
	PerToken bool `json:"perToken,omitempty"`
}

// BelowBandReading is one reading below the band, with the sequences its
// replica ran: what floor B is read from.
type BelowBandReading struct {
	At      time.Time `json:"at"`
	K       float64   `json:"k"`
	ITLSec  float64   `json:"itlSec"`
	Running float64   `json:"running,omitempty"`
}

// K2Evidence is one k2 key's admitted readings, and the first reading held
// for confirmation when there is one.
type K2Evidence struct {
	Readings []K2Reading `json:"readings,omitempty"`
	Held     *K2Reading  `json:"held,omitempty"`
	Args     string      `json:"args,omitempty"`
}

// K2Reading is one admitted saturated-KV reading, in tokens.
type K2Reading struct {
	At     time.Time `json:"at"`
	Tokens float64   `json:"tokens"`
}

// ExposureReading is one settle period's highest fill served without
// saturating.
type ExposureReading struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	Fill float64   `json:"fill"`
}

// MuReading is one saturated service-rate reading, in requests a second.
type MuReading struct {
	At time.Time `json:"at"`
	Mu float64   `json:"mu"`
}

// ShareReading is one cycle's f raw share of a prefill variant at its pod
// count.
type ShareReading struct {
	At    time.Time `json:"at"`
	Pods  int       `json:"pods"`
	Share float64   `json:"share"`
}
