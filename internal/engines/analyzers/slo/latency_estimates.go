package slo

// SwitchLatencyEstimates is the replay switch for the latency estimates
// (whatif.FitTrend, whatif.Envelope.EstimateBand): on, every TTFT and TPOT
// figure the capacity planner is asked for also carries an estimate, with
// a source, a reason and a calibrated band. The model's figure where it
// priced one; where it refused, the source's own measured trend against
// load per pod inside the load it was measured at; past that load, the
// trend at the edge, as a bound. The figure itself does not move: a refusal
// stays a refusal, and nothing the planner sizes or scores reads the
// estimate. Off from the constructor: the controller keeps refusing and
// holding on a figure its model refused, and never sizes on a trend. The
// planner's replay turns it on (learnreplay.PlannerSwitches). In the
// controller it reaches the report-only v2 figures alone: on, each
// llmsm_slo_predicted_ttft_seconds and llmsm_slo_predicted_tpot_seconds
// figure of a model the v2 models run for carries the planner's calibrated
// band beside it, llmsm_slo_predicted_band_seconds (predictionBand), which
// nothing sizes on. The refused-figure estimates, which read the source's
// measured trend, are the planner's only
// (llm-d-incubation/llm-d-scaling-manager#169).
const SwitchLatencyEstimates = "slo-latency-estimates"
