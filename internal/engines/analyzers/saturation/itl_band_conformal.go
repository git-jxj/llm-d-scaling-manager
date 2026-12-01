package saturation

// SwitchITLBandConformal is the replay switch for a TPOT's ITL band
// calibrated per class (whatif.Envelope.CalibrateITLBand; issue
// llm-d-incubation/llm-d-scaling-manager#558). On, the bootstrap band of a
// TPOT priced on one ITL line (a figure with no band: a band of no width) is
// widened at each edge by the conformal quantile the shared envelope holds
// for the fleet's class cell and the figure's statistic, else pooled, and
// names that row. No point figure moves. Off, every band is the bootstrap's,
// as before this switch.
//
// The analyzer accepts the switch and does nothing with it: the bands are
// the capacity planner's (learnreplay.StatesFrom reads the switch from its
// own options), and the controller prices no ITL band today. Off from the
// constructor; the planner's replay turns it on (learnreplay.PlannerSwitches).
// A controller that comes to band its TPOT reads the same rows through
// whatif.Envelope.CalibrateITLBand, by turning this on in its own
// constructor, after its own validation.
const SwitchITLBandConformal = "itl-band-conformal"
