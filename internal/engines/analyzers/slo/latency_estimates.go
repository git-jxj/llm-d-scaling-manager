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
// controller it reaches the report-only v2 figures alone: on, the
// figures of a model the v2 models run for that are the planner's own (the
// ttft-mixture TTFT, the slo learner's TPOT) carry its calibrated band
// beside them, llmsm_slo_predicted_band_seconds (predictionBand), which
// nothing sizes on. The refused-figure estimates, which read the source's
// measured trend, are the planner's only
// (llm-d-incubation/llm-d-scaling-manager#169).
const SwitchLatencyEstimates = "slo-latency-estimates"
