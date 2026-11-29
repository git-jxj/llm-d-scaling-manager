package saturation

import (
	"maps"
	"slices"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The start-time spread the capacity planner's day plan leads on (expert
// review E5). The estimate the floor sizes on is an EWMA of admitted
// starts, close to their mean; a replica ordered one mean start before its
// bucket is late about half the time. The day plan's lead takes a high
// quantile of the same admitted starts instead, so the kept samples are
// exactly the ones the estimate folded: the outlier guard, the rollout
// hold and the warm-pool exclusion all apply first.

// SwitchStartKeepsAdmittedStarts is the replay switch for expert review E5:
// on, the analyzer keeps every start it admits per start key, and
// StartQuantileSecondsByRole reads their spread. A run of
// startConfirmPods refused starts that confirms a change of the world
// replaces what was kept with the run's starts, as it replaces the
// estimate. Off, nothing is kept and nothing reads it. Planner-only: off
// from the constructor, on in learnreplay.PlannerSwitches. The kept starts
// are not bounded: a replay is finite, and a controller port needs a bound
// first (issue llm-d-incubation/llm-d-scaling-manager#169).
const SwitchStartKeepsAdmittedStarts = "start-keeps-admitted-starts"

// StartLeadQuantile is the quantile of a role's admitted starts the day
// plan's lead takes: the review's p90.
const StartLeadQuantile = 0.9

// keepAdmittedStartLocked keeps sample, a start key admitted, with
// SwitchStartKeepsAdmittedStarts on. Callers hold a.mu.
func (a *SaturationAnalyzer) keepAdmittedStartLocked(key string, sample float64) {
	if !a.startKeepsAdmitted || !(sample > 0) {
		return
	}
	a.startAdmitted[key] = append(a.startAdmitted[key], sample)
}

// restartAdmittedStartsLocked replaces what key kept with samples, the
// starts of a run that confirmed a change of the world, with
// SwitchStartKeepsAdmittedStarts on: the starts before it describe the
// world it replaced. Callers hold a.mu.
func (a *SaturationAnalyzer) restartAdmittedStartsLocked(key string, samples []float64) {
	if !a.startKeepsAdmitted {
		return
	}
	delete(a.startAdmitted, key)
	for _, s := range samples {
		a.keepAdmittedStartLocked(key, s)
	}
}

// StartQuantileSecondsByRole is, for each canonical role of input with a
// variant that kept admitted starts, the q quantile of its slowest such
// variant's starts, in seconds (whatif.SampleQuantile), and whether
// SwitchStartKeepsAdmittedStarts is on. The slowest, as RoleStartSeconds
// is: a replica is not serving until the slowest variant of its role is.
// Off, it is nil and false; on with no start kept, empty and true.
func (a *SaturationAnalyzer) StartQuantileSecondsByRole(input domain.AnalyzerInput, q float64) (map[string]float64, bool) {
	keys := make(map[string]string, len(input.VariantStates))
	for _, vs := range input.VariantStates {
		// Outside the lock: itlWindowKey takes a.mu (startSecondsPerRole).
		keys[vs.VariantName] = a.itlWindowKey(input.Namespace, input.ModelID, vs.VariantName,
			vs.AcceleratorName, vs.GPUsPerReplica)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.startKeepsAdmitted {
		return nil, false
	}
	roleOf := make(map[string]string, len(input.VariantStates))
	for _, vs := range input.VariantStates {
		roleOf[vs.VariantName] = domain.CanonicalRole(vs.Role)
	}
	out := map[string]float64{}
	for _, variant := range slices.Sorted(maps.Keys(roleOf)) {
		kept := a.startAdmitted[keys[variant]]
		if len(kept) == 0 {
			continue
		}
		role := roleOf[variant]
		if v := whatif.SampleQuantile(kept, q); v > out[role] {
			out[role] = v
		}
	}
	return out, true
}
