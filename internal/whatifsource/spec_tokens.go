package whatifsource

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/prometheus/common/model"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
)

// A capture reads no Deployment: each variant's parameters come from a
// stand-in launched with the capture's --engine-args (scaleTargetOf), so an
// engine that ran speculative decoding is filed with no speculative
// configuration, and every reader of the filed parameters prices it as K = 0
// (no draft slots in the step budget, no accepted-count bound on the ITL
// reading). The window's own spec-decode counters hold K: vLLM counts K draft
// tokens per draft, and one accepted-token counter per draft position. They are
// read per variant, from the variant's own Pods, because a namespace-wide sum
// mixes a prefill variant's K with a decode variant's.

// The flags a capture can carry about speculative decoding read from counters.
const (
	// FlagSpecTokensFromCounters: a variant's flags state no
	// --speculative-config, its spec-decode counters show K draft tokens per
	// draft, and the capture filed K. A format: the variant, K, and the
	// filed configuration.
	FlagSpecTokensFromCounters = "variant %s: no --speculative-config in the flags, but its spec-decode counters " +
		"read %d draft tokens per draft (draft tokens over drafts, and as many accepted-token positions): filed as %s"
	// FlagSpecTokensUnread: a variant's spec-decode counters increased over
	// the window, but they do not read as one K, so nothing is filed and the
	// variant is priced as K = 0. A format: the variant, and why.
	FlagSpecTokensUnread = "variant %s: its spec-decode counters increased over the window, but %s: " +
		"no speculative configuration filed, so it is priced as K = 0"
	// FlagSpecTokensUnchecked: a spec-decode counter's query failed, so no
	// variant's K was read from the counters. A format: the error.
	FlagSpecTokensUnchecked = "spec-decode counters unreadable (%s): no variant's speculative configuration read from them"
)

// The spec-decode counters K is read from.
const (
	specDraftsSeries      = "vllm:spec_decode_num_drafts_total"
	specDraftTokensSeries = "vllm:spec_decode_num_draft_tokens_total"
	specPerPosSeries      = "vllm:spec_decode_num_accepted_tokens_per_pos_total"
	// specPositionLabel is the per-position counter's position label.
	specPositionLabel = "position"
	// specTokensTolerance is how far draft tokens over drafts may sit from
	// an integer and still read as K.
	specTokensTolerance = 1e-3
)

// specCounts is one variant's spec-decode counters over the window: the
// increase of drafts and of draft tokens, summed over its Pods, and the draft
// positions its accepted-token counter has a series for.
type specCounts struct {
	drafts, draftTokens float64
	positions           map[string]bool
}

// specCountsQuery is metric in namespace summed per Pod (either Pod label),
// and by the labels by.
func specCountsQuery(metric, namespace string, by ...string) string {
	labels := append([]string{"pod", "pod_name"}, by...)
	return "sum by (" + strings.Join(labels, ", ") + ") (" + metric +
		`{namespace="` + source.EscapePromQLValue(namespace) + `"})`
}

// podOf is the Pod a sample names: its pod label, else its pod_name.
func podOf(m model.Metric) string {
	if name := string(m["pod"]); name != "" {
		return name
	}
	return string(m["pod_name"])
}

// checkSpecTokens reads the spec-decode counters of every variant over the
// window, on an API of its own, as checkOptional does: pods maps each engine
// Pod to its variant (windowScan.pods). A query that fails is not the
// capture's failure: it returns no counts and a FlagSpecTokensUnchecked line.
// Only a cancelled ctx stops it. SGLang publishes no such counters, and is not
// asked. It returns the counts by variant, the flags, and the range queries
// and samples it took.
func checkSpecTokens(ctx context.Context, opts Options, pods map[string]string,
	maxSamples int) (map[string]*specCounts, []string, int, int, error) {
	if opts.Engine == inferenceengine.EngineSGLang {
		return nil, nil, 0, 0, nil
	}
	api := newWindowAPI(opts.Prometheus, opts.From, opts.To, opts.Step, opts.RangeQueryPoints, nil)
	api.maxSamples = maxSamples
	counts := map[string]*specCounts{}
	of := func(pod string) *specCounts {
		v := pods[pod]
		if v == "" {
			return nil
		}
		if counts[v] == nil {
			counts[v] = &specCounts{positions: map[string]bool{}}
		}
		return counts[v]
	}
	queries := 0
	fetch := func(metric string, by ...string) (map[model.Time]model.Vector, error) {
		queries++
		byTime, _, err := api.fetch(ctx, specCountsQuery(metric, opts.Namespace, by...))
		return byTime, err
	}
	failed := func(err error) (map[string]*specCounts, []string, int, int, error) {
		if ctx.Err() != nil {
			return nil, nil, 0, 0, ctx.Err()
		}
		return nil, []string{fmt.Sprintf(FlagSpecTokensUnchecked, err.Error())}, queries, api.held(), nil
	}
	for _, q := range []struct {
		metric string
		add    func(c *specCounts, inc float64)
	}{
		{specDraftsSeries, func(c *specCounts, inc float64) { c.drafts += inc }},
		{specDraftTokensSeries, func(c *specCounts, inc float64) { c.draftTokens += inc }},
	} {
		byTime, err := fetch(q.metric)
		if err != nil {
			return failed(err)
		}
		for pod, inc := range increases(byTime, podOf) {
			if c := of(pod); c != nil {
				q.add(c, inc)
			}
		}
	}
	// A position counts where its series is present at any step, whether
	// or not it accepted a token.
	byTime, err := fetch(specPerPosSeries, specPositionLabel)
	if err != nil {
		return failed(err)
	}
	for _, vec := range byTime {
		for _, s := range vec {
			if c := of(podOf(s.Metric)); c != nil {
				c.positions[string(s.Metric[specPositionLabel])] = true
			}
		}
	}
	return counts, nil, queries, api.held(), nil
}

// specTokensOf is the K a variant's counters read: draft tokens over drafts,
// an integer within specTokensTolerance that equals the number of positions
// its accepted-token counter has. why says, when ok is false, what read
// otherwise. Counters that did not increase read nothing and say nothing.
func specTokensOf(c *specCounts) (k int, why string, ok bool) {
	if c == nil || !(c.drafts > 0) {
		return 0, "", false
	}
	ratio := c.draftTokens / c.drafts
	r := math.Round(ratio)
	if r < 1 || math.IsInf(ratio, 0) || math.Abs(ratio-r) > specTokensTolerance {
		return 0, fmt.Sprintf("draft tokens over drafts is %.4g, not a whole number of tokens", ratio), false
	}
	if len(c.positions) != int(r) {
		return 0, fmt.Sprintf("draft tokens over drafts is %d, but the accepted-token counter has %d positions",
			int(r), len(c.positions)), false
	}
	return int(r), "", true
}

// applySpecTokens files K, read from its counters (specTokensOf), on each vLLM
// variant whose flags state no speculative configuration and whose counters
// increased, as vLLM's own JSON form ({"num_speculative_tokens":K}); a variant
// whose counters increased but read no K is left as it is. Either way a flag
// line names the variant. A variant whose flags state a configuration keeps
// it.
func applySpecTokens(variants []learnreplay.CaptureVariant, counts map[string]*specCounts) []string {
	var flags []string
	for i := range variants {
		v := &variants[i]
		if v.Params.Engine != inferenceengine.EngineVLLM || v.Params.SpeculativeConfig != "" {
			continue
		}
		c := counts[v.Name]
		k, why, ok := specTokensOf(c)
		switch {
		case ok:
			v.Params.SpeculativeConfig = fmt.Sprintf(`{"num_speculative_tokens":%d}`, k)
			flags = append(flags, fmt.Sprintf(FlagSpecTokensFromCounters, v.Name, k, v.Params.SpeculativeConfig))
		case why != "":
			flags = append(flags, fmt.Sprintf(FlagSpecTokensUnread, v.Name, why))
		}
	}
	return flags
}

// increases is each key's counter increase over the window, read from its
// samples step by step as rate() reads a counter: a fall is a restart, and the
// value after it counts in full. key names the series a sample adds to; a key
// has an entry once it was read at two steps.
func increases(byTime map[model.Time]model.Vector, key func(model.Metric) string) map[string]float64 {
	last := map[string]float64{}
	by := map[string]float64{}
	for _, at := range slices.Sorted(maps.Keys(byTime)) {
		for _, sample := range byTime[at] {
			k := key(sample.Metric)
			v := float64(sample.Value)
			prev, seen := last[k]
			switch {
			case !seen:
			case v >= prev:
				by[k] += v - prev
			default:
				by[k] += v
			}
			last[k] = v
		}
	}
	return by
}
