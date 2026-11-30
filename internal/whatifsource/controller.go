package whatifsource

import (
	"context"
	"math"
	"strings"

	"github.com/prometheus/common/model"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learn"
)

// ControllerSeries are the controller's series a capture reads, in the
// order the window line records them: X and Y (what the analyzers asked for,
// and what the variant gets after the limiters and the share), the part of
// X minus Y each reason accounts for, and the latency the slo analyzer
// predicts at the running replicas, its own learner's.
var ControllerSeries = []string{
	constants.LLMSMReplicasSuggested, constants.LLMSMReplicasProvided, constants.LLMSMReplicasShort,
	constants.LLMSMSLOPredictedTTFTSeconds, constants.LLMSMSLOPredictedTPOTSeconds,
}

// exportedNamespace is the label Prometheus moves a scraped series' own
// namespace label to when the scrape target's namespace takes its place:
// on the controller's series, the model's namespace, while namespace is
// the controller's (docs/reference/prometheus.md).
const exportedNamespace = "exported_namespace"

// labelIs is one equality matcher of a series selector: label = value, and
// value "" matches a series without the label.
type labelIs struct{ label, value string }

// controllerRead is how each of ControllerSeries is read: the label beside
// variant_name it is read by ("" for none), a matcher of its own beyond the
// namespace's, and a label it is summed over (after the most any controller
// instance published of each).
var controllerRead = map[string]struct {
	by    string
	match []labelIs
	sum   string
}{
	// The analyzers' own X: learner ttft-mixture is what they would ask on
	// the v2 TTFT model, a would-be figure beside it.
	constants.LLMSMReplicasSuggested: {match: []labelIs{{constants.LabelLearner, ""}}},
	// A reason quota is short once per quota entry that bounds the variant.
	constants.LLMSMReplicasShort:           {by: constants.LabelReason, sum: constants.LabelLimiterName},
	constants.LLMSMSLOPredictedTTFTSeconds: {by: constants.LabelStatistic, match: []labelIs{{constants.LabelLearner, learn.SLO}}},
	constants.LLMSMSLOPredictedTPOTSeconds: {by: constants.LabelStatistic, match: []labelIs{{constants.LabelLearner, learn.SLO}}},
}

// controllerSelectors are the selectors ControllerQuery reads series by in
// namespace, any of them selecting: the model's namespace as Prometheus
// scrapes the controller (exported_namespace), and as one that honors the
// controller's labels keeps it (namespace, with no exported_namespace).
func controllerSelectors(namespace, series string) [][]labelIs {
	own := controllerRead[series].match
	return [][]labelIs{
		append([]labelIs{{exportedNamespace, namespace}}, own...),
		append([]labelIs{{constants.LabelNamespace, namespace}, {exportedNamespace, ""}}, own...),
	}
}

// ControllerQuery is the PromQL that reads series, one of ControllerSeries,
// for each variant in namespace: the most any controller instance
// published, by variant (and by the series' own label: the reason, the
// statistic). The series carry the variant's name in variant_name, the
// name the capture gives the variant (the scaler the engine names it by).
// The model's namespace is in exported_namespace as Prometheus scrapes the
// controller, its own namespace in namespace; a Prometheus that honors the
// controller's labels keeps the model's in namespace and writes no
// exported_namespace. Both are read.
func ControllerQuery(namespace, series string) string {
	c := controllerRead[series]
	by := constants.LabelVariantName
	if c.by != "" {
		by += ", " + c.by
	}
	selectors := controllerSelectors(namespace, series)
	sels := make([]string, 0, len(selectors))
	for _, s := range selectors {
		ms := make([]string, len(s))
		for i, m := range s {
			ms[i] = m.label + `="` + source.EscapePromQLValue(m.value) + `"`
		}
		sels = append(sels, series+"{"+strings.Join(ms, ", ")+"}")
	}
	q := strings.Join(sels, " or ")
	if c.sum != "" {
		return "sum by (" + by + ") (max by (" + by + ", " + c.sum + ") (" + q + "))"
	}
	return "max by (" + by + ") (" + q + ")"
}

// controllerReadings is what a capture read of the controller's series:
// each series as the window line records it, and each step's reading by
// variant. A step or variant with no sample is not in at: it is absent,
// never 0.
type controllerReadings struct {
	series []learnreplay.CaptureSeries
	at     map[model.Time]map[string]*domain.ControllerReading
}

// reading is variant's reading at at, made where there is none yet.
func (c *controllerReadings) reading(at model.Time, variant string) *domain.ControllerReading {
	if c.at == nil {
		c.at = map[model.Time]map[string]*domain.ControllerReading{}
	}
	if c.at[at] == nil {
		c.at[at] = map[string]*domain.ControllerReading{}
	}
	r := c.at[at][variant]
	if r == nil {
		r = &domain.ControllerReading{}
		c.at[at][variant] = r
	}
	return r
}

// checkController reads the controller's series over the window, as
// checkOptional reads an optional series: on an API of its own, one range
// query a series at the capture's step. None is required: a window with no
// controller records each absent, and a query that fails (a Prometheus that
// refuses it, say) records that series unchecked with why. Neither is a 0.
// Only a cancelled ctx stops the capture. It returns the range queries and
// samples it took.
func checkController(ctx context.Context, opts Options, maxSamples int) (controllerReadings, int, int, error) {
	api := newWindowAPI(opts.Prometheus, opts.From, opts.To, opts.Step, opts.RangeQueryPoints, nil)
	api.maxSamples = maxSamples
	var out controllerReadings
	for _, name := range ControllerSeries {
		cs := learnreplay.CaptureSeries{Name: name}
		byTime, _, err := api.fetch(ctx, ControllerQuery(opts.Namespace, name))
		if err != nil {
			if ctx.Err() != nil {
				return out, 0, 0, ctx.Err()
			}
			cs.Err = err.Error()
			out.series = append(out.series, cs)
			continue
		}
		by := model.LabelName(controllerRead[name].by)
		for at, vec := range byTime {
			for _, s := range vec {
				v := float64(s.Value)
				variant := string(s.Metric[constants.LabelVariantName])
				if variant == "" || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
					continue
				}
				label := ""
				if by != "" {
					if label = string(s.Metric[by]); label == "" {
						continue
					}
				}
				if setReading(out.reading(at, variant), name, label, v) {
					cs.Present = true
				}
			}
		}
		out.series = append(out.series, cs)
	}
	return out, len(ControllerSeries), api.held(), nil
}

// setReading records one sample of series, read by label, on r, and says
// whether it held a figure: a reason's short of 0 holds none.
func setReading(r *domain.ControllerReading, series, label string, v float64) bool {
	switch series {
	case constants.LLMSMReplicasSuggested:
		r.Suggested, r.SuggestedSet = int(math.Round(v)), true
	case constants.LLMSMReplicasProvided:
		r.Provided, r.ProvidedSet = int(math.Round(v)), true
	case constants.LLMSMReplicasShort:
		if !(v > 0) {
			return false
		}
		if r.Short == nil {
			r.Short = map[string]int{}
		}
		r.Short[label] = int(math.Round(v))
	case constants.LLMSMSLOPredictedTTFTSeconds:
		if r.TTFTSeconds == nil {
			r.TTFTSeconds = map[string]float64{}
		}
		r.TTFTSeconds[label] = v
	case constants.LLMSMSLOPredictedTPOTSeconds:
		if r.TPOTSeconds == nil {
			r.TPOTSeconds = map[string]float64{}
		}
		r.TPOTSeconds[label] = v
	default:
		return false
	}
	return true
}

// setControllerReadings stamps each captured cycle's variant states with
// what the controller published for the variant at the cycle's step
// (domain.VariantReplicaState.Controller), where it published anything.
func setControllerReadings(cycles []stepCycle, c controllerReadings) {
	if len(c.at) == 0 {
		return
	}
	for i := range cycles {
		byVariant := c.at[model.TimeFromUnixNano(cycles[i].at.UnixNano())]
		states := cycles[i].cycle.Input.VariantStates
		for j := range states {
			if r, ok := byVariant[states[j].VariantName]; ok {
				states[j].Controller = r
			}
		}
	}
}

// ControllerText is the line the capture prints of the controller's
// series: those present, those absent, and those unchecked and why.
func ControllerText(series []learnreplay.CaptureSeries) string {
	var present, absent, unchecked []string
	for _, c := range series {
		switch {
		case c.Err != "":
			unchecked = append(unchecked, c.Name+": "+c.Err)
		case !c.Present:
			absent = append(absent, c.Name)
		default:
			present = append(present, c.Name)
		}
	}
	var parts []string
	if len(present) > 0 {
		parts = append(parts, "present "+strings.Join(present, ", "))
	}
	if len(absent) > 0 {
		parts = append(parts, "absent "+strings.Join(absent, ", ")+" (no controller published it in the window)")
	}
	if len(unchecked) > 0 {
		parts = append(parts, "unchecked "+strings.Join(unchecked, "; "))
	}
	if len(parts) == 0 {
		return "controller's series: none read"
	}
	return "controller's series: " + strings.Join(parts, "; ")
}
