package slo

// SwitchLatencyEstimates is the replay switch for the latency estimates
// (whatif.FitTrend, whatif.Envelope.EstimateBand): on, every TTFT and TPOT
// figure the capacity planner is asked for also carries an estimate, with
// a source, a reason and a calibrated band. The model's figure where it
// priced one; where it refused, the source's own measured trend against
// load per pod inside the load it was measured at; past that load, the
// trend at the edge, as a bound. A plan's limit the model refused, and the
// headroom read off it, carry one too, in r/s: the rate at which that trend
// reads the SLO's target (whatif.Trend.LoadAt, LoadQuantile), the fleet's
// the lower of the roles'. The figure itself does not move: a refusal
// stays a refusal, and nothing the planner sizes or scores reads the
// estimate. Off from the constructor: the controller keeps refusing and
// holding on a figure its model refused, and never sizes on a trend. The
// planner's replay turns it on (learnreplay.PlannerSwitches). Nothing in
// Analyze reads it yet; a controller port is
// llm-d-incubation/llm-d-scaling-manager#169's. The limit estimates need no
// controller counterpart before that port: the controller sizes on no limit
// the model refused (it holds), and the estimates are read by nothing that
// sizes. The inversion lives in the shared whatif package for the port.
const SwitchLatencyEstimates = "slo-latency-estimates"
