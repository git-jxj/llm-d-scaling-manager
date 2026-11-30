package whatifsource

import (
	"context"
	"fmt"
	"math"

	"github.com/prometheus/common/model"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
)

// ControllerQuery is the PromQL that reads the replicas the controller
// published for each variant in namespace (constants.LLMSMDesiredReplicas):
// the most any controller instance published, by variant. The series
// carries the variant's name in variant_name, the name the capture gives
// the variant (the scaler the engine names it by).
func ControllerQuery(namespace string) string {
	return "max by (" + constants.LabelVariantName + ") (" + constants.LLMSMDesiredReplicas +
		`{` + constants.LabelNamespace + `="` + source.EscapePromQLValue(namespace) + `"})`
}

// controllerReplicas is what a capture read of the controller's published
// replicas: the series as the window line records it, and each step's
// replicas by variant. A step or variant with no sample is not in at: it is
// absent, never 0.
type controllerReplicas struct {
	series learnreplay.CaptureSeries
	at     map[model.Time]map[string]int
}

// checkController reads the controller's published replicas over the
// window, as checkOptional reads an optional series: on an API of its own,
// one range query at the capture's step. The series is never required: a
// window with no controller records it absent, and a query that fails (a
// Prometheus that refuses it, say) records it unchecked with why. Neither
// is a 0. Only a cancelled ctx stops the capture. It returns the range
// queries and samples it took.
func checkController(ctx context.Context, opts Options, maxSamples int) (controllerReplicas, int, int, error) {
	api := newWindowAPI(opts.Prometheus, opts.From, opts.To, opts.Step, opts.RangeQueryPoints, nil)
	api.maxSamples = maxSamples
	out := controllerReplicas{series: learnreplay.CaptureSeries{Name: constants.LLMSMDesiredReplicas}}
	byTime, _, err := api.fetch(ctx, ControllerQuery(opts.Namespace))
	if err != nil {
		if ctx.Err() != nil {
			return out, 0, 0, ctx.Err()
		}
		out.series.Err = err.Error()
		return out, 1, api.held(), nil
	}
	for at, vec := range byTime {
		for _, s := range vec {
			v := float64(s.Value)
			name := string(s.Metric[constants.LabelVariantName])
			if name == "" || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
				continue
			}
			if out.at == nil {
				out.at = map[model.Time]map[string]int{}
			}
			if out.at[at] == nil {
				out.at[at] = map[string]int{}
			}
			out.at[at][name] = int(math.Round(v))
		}
	}
	out.series.Present = len(out.at) > 0
	return out, 1, api.held(), nil
}

// setControllerReplicas stamps each captured cycle's variant states with the
// replicas the controller published for the variant at the cycle's step
// (domain.VariantReplicaState.ControllerDesired), where it published any.
func setControllerReplicas(cycles []stepCycle, c controllerReplicas) {
	if len(c.at) == 0 {
		return
	}
	for i := range cycles {
		byVariant := c.at[model.TimeFromUnixNano(cycles[i].at.UnixNano())]
		states := cycles[i].cycle.Input.VariantStates
		for j := range states {
			if n, ok := byVariant[states[j].VariantName]; ok {
				states[j].ControllerDesired, states[j].ControllerDesiredSet = n, true
			}
		}
	}
}

// ControllerText is the line the capture prints of the controller's
// published replicas: present, absent, or unchecked and why.
func ControllerText(c learnreplay.CaptureSeries) string {
	switch {
	case c.Err != "":
		return fmt.Sprintf("controller's replicas: unchecked %s: %s", c.Name, c.Err)
	case !c.Present:
		return "controller's replicas: absent " + c.Name + " (no controller published it in the window)"
	}
	return "controller's replicas: present " + c.Name
}
