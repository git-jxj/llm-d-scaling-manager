package steadystate

import (
	"fmt"
	"maps"
	"slices"

	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
)

// This file is the one production path that calls the analyzers' replay
// switch hooks (SetSwitchesForReplay, ReplaySwitchNames). A test in
// learnreplay holds that no other file does
// (TestSwitchHooks_NoProductionPathCallsThem), and that every name accepted
// here has a row in the switch registry (TestGoldens_EverySwitchHasARow,
// TestControllerAnalyzerSwitches_EveryNameHasARow).

// AnalyzerSwitchNames is every switch name LLMSM_ANALYZER_SWITCHES accepts
// (config.AnalyzerSwitchesKey), sorted: the replay switches of the
// saturation and slo analyzers.
func AnalyzerSwitchNames() []string {
	names := append(saturation.ReplaySwitchNames(), slo.ReplaySwitchNames()...)
	slices.Sort(names)
	return slices.Compact(names)
}

// switchHook is one analyzer's replay switch hook and the names it accepts.
type switchHook struct {
	known func(string) bool
	set   func(map[string]bool) error
}

// analyzerSwitchHooks are the hooks of sat and s, by package.
func analyzerSwitchHooks(sat *saturation.SaturationAnalyzer, s *slo.Analyzer) map[string]switchHook {
	return map[string]switchHook{
		"saturation": {known: containsFunc(saturation.ReplaySwitchNames()), set: sat.SetSwitchesForReplay},
		"slo":        {known: containsFunc(slo.ReplaySwitchNames()), set: s.SetSwitchesForReplay},
	}
}

// containsFunc reports membership in names.
func containsFunc(names []string) func(string) bool {
	return func(name string) bool { return slices.Contains(names, name) }
}

// applyAnalyzerSwitches turns on each switch names lists, on every analyzer
// whose hook knows it, once, when the engine builds its analyzers. It
// returns the names turned on and the names refused (no hook knows them, or
// the hook failed), each sorted. With no names it calls no hook, so every
// analyzer stays exactly as its constructor left it.
func applyAnalyzerSwitches(names []string, hooks map[string]switchHook) (on, rejected []string) {
	if len(names) == 0 {
		return nil, nil
	}
	byPackage := map[string]map[string]bool{}
	for _, name := range names {
		known := false
		for pkg, h := range hooks {
			if h.known(name) {
				known = true
				if byPackage[pkg] == nil {
					byPackage[pkg] = map[string]bool{}
				}
				byPackage[pkg][name] = true
			}
		}
		if !known {
			rejected = append(rejected, name)
		}
	}
	accepted := map[string]bool{}
	for _, pkg := range slices.Sorted(maps.Keys(byPackage)) {
		set := byPackage[pkg]
		if err := hooks[pkg].set(set); err != nil {
			ctrl.Log.Error(err, "Analyzer switches not applied", "package", pkg, "key", config.AnalyzerSwitchesKey)
			for name := range set {
				rejected = append(rejected, name)
			}
			continue
		}
		for name := range set {
			accepted[name] = true
		}
	}
	for name := range accepted {
		if !slices.Contains(rejected, name) {
			on = append(on, name)
		}
	}
	slices.Sort(on)
	slices.Sort(rejected)
	return on, slices.Compact(rejected)
}

// logAnalyzerSwitches says which switches LLMSM_ANALYZER_SWITCHES turned
// on, and which names it refused. Nothing when the key is unset.
func logAnalyzerSwitches(on, rejected []string) {
	if len(rejected) > 0 {
		ctrl.Log.Error(fmt.Errorf("%d analyzer switch name(s) unknown: %v", len(rejected), rejected),
			"Analyzer switch names rejected; each name must be a switch of the saturation or slo analyzer. "+
				"The others apply; fix the list and restart the controller",
			"key", config.AnalyzerSwitchesKey, "rejected", rejected, "on", on)
	}
	if len(on) > 0 {
		ctrl.Log.Info("Analyzer switches turned on at start; a change needs a restart",
			"key", config.AnalyzerSwitchesKey, "on", on)
	}
}
