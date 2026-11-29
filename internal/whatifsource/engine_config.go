package whatifsource

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/prometheus/common/model"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/source"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
)

// The engine configuration a capture reads from the cluster's own metrics
// (Options.RecordEngineDetail, learnreplay.CaptureEngineConfig). A
// kubeconfig sees only today's workloads and kube-state-metrics exports no
// container arguments, so a past window's launch flags are read where a
// metric states them: the scaling manager's llmsm_engine_config, which a
// controller publishes from the flags it parsed, and vLLM's
// vllm:cache_config_info, which every vLLM Pod publishes. Neither is
// required; a window without them records no entry.

// engineConfigQuery is the controller's engine configuration series of a
// namespace: the variant's namespace is the series' own namespace label, kept
// as namespace where Prometheus honors it and as exported_namespace where the
// scrape writes the controller's own (engineConfigNamespace).
func engineConfigQuery(namespace string) string {
	ns := source.EscapePromQLValue(namespace)
	return fmt.Sprintf(`%[1]s{namespace="%[2]s"} or %[1]s{exported_namespace="%[2]s"}`, constants.LLMSMEngineConfig, ns)
}

// cacheConfigQuery is the namespace's vLLM cache configuration series.
func cacheConfigQuery(namespace string) string {
	return fmt.Sprintf(`%s{namespace="%s"}`, constants.VLLMCacheConfigInfo, source.EscapePromQLValue(namespace))
}

// engineConfigNamespace is the variant namespace a controller series names:
// exported_namespace where the scrape renamed the series' own, namespace
// otherwise.
func engineConfigNamespace(m model.Metric) string {
	if ns := string(m["exported_namespace"]); ns != "" {
		return ns
	}
	return string(m["namespace"])
}

// scrapeLabels are the labels a scrape, or the series' place in the fleet,
// adds: dropped from a configuration's labels, so two Pods or two scrapes of
// one configuration state one entry.
var scrapeLabels = map[string]bool{
	model.MetricNameLabel: true, "namespace": true, "exported_namespace": true, "pod": true, "pod_name": true,
	"instance": true, "job": true, "container": true, "endpoint": true, "service": true, "node": true,
	"uid": true, "prometheus": true, "prometheus_replica": true, "engine": true,
	constants.LabelModelName: true, constants.LabelVariantName: true, constants.LabelControllerInstance: true,
}

// configLabels is m's labels less scrapeLabels.
func configLabels(m model.Metric) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		if !scrapeLabels[string(k)] {
			out[string(k)] = string(v)
		}
	}
	return out
}

// labelsKey is a stable key of labels.
func labelsKey(labels map[string]string) string {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(labels[k])
		b.WriteByte(0)
	}
	return b.String()
}

// engineConfigRuns collects the configurations a window states, one run per
// configuration and unbroken stretch of steps.
type engineConfigRuns struct {
	// open is, by variant, source and configuration, the run the previous
	// step extended; closed is every run that ended.
	open   map[string]*learnreplay.CaptureEngineConfig
	closed []learnreplay.CaptureEngineConfig
}

func newEngineConfigRuns() *engineConfigRuns {
	return &engineConfigRuns{open: map[string]*learnreplay.CaptureEngineConfig{}}
}

// observe records the configurations stated at step at: seen, by run key.
// A run open at the previous step and not seen at this one is closed, and one
// seen afresh is opened.
func (r *engineConfigRuns) observe(at time.Time, seen map[string]learnreplay.CaptureEngineConfig) {
	for k, run := range r.open {
		if _, ok := seen[k]; !ok {
			r.closed = append(r.closed, *run)
			delete(r.open, k)
		}
	}
	for k, c := range seen {
		if run := r.open[k]; run != nil {
			run.To = at
			continue
		}
		c.From, c.To = at, at
		r.open[k] = &c
	}
}

// runs is every run, by model, variant, source and start.
func (r *engineConfigRuns) runs() []learnreplay.CaptureEngineConfig {
	out := slices.Clone(r.closed)
	for _, run := range r.open {
		out = append(out, *run)
	}
	slices.SortFunc(out, func(a, b learnreplay.CaptureEngineConfig) int {
		for _, c := range []int{strings.Compare(a.ModelID, b.ModelID), strings.Compare(a.Variant, b.Variant),
			strings.Compare(a.Source, b.Source), a.From.Compare(b.From)} {
			if c != 0 {
				return c
			}
		}
		return strings.Compare(labelsKey(a.Labels), labelsKey(b.Labels))
	})
	return out
}

// engineConfigsAt is the configurations stated at the step api is set to:
// each controller series of a variant the scan found, and each cache series
// of a Pod f attributes, keyed by run (variant, source, configuration).
func engineConfigsAt(ctx context.Context, api *windowAPI, f *fleet, opts Options,
	variants map[string]*variantInfo, at time.Time) (map[string]learnreplay.CaptureEngineConfig, error) {
	seen := map[string]learnreplay.CaptureEngineConfig{}
	add := func(variant, src string, labels map[string]string) {
		v := variants[variant]
		if v == nil {
			return
		}
		seen[variant+"\x00"+src+"\x00"+labelsKey(labels)] = learnreplay.CaptureEngineConfig{
			ModelID: v.model, Variant: variant, Source: src, Labels: labels}
	}
	val, _, _, err := api.Query(ctx, engineConfigQuery(opts.Namespace), at)
	if err != nil {
		return nil, err
	}
	vec, _ := val.(model.Vector)
	for _, s := range vec {
		if engineConfigNamespace(s.Metric) != opts.Namespace {
			continue
		}
		v := variants[string(s.Metric[constants.LabelVariantName])]
		if v == nil || v.model != string(s.Metric[constants.LabelModelName]) {
			continue
		}
		add(string(s.Metric[constants.LabelVariantName]), learnreplay.EngineConfigFromController, configLabels(s.Metric))
	}
	if opts.Engine != inferenceengine.EngineSGLang {
		val, _, _, err = api.Query(ctx, cacheConfigQuery(opts.Namespace), at)
		if err != nil {
			return nil, err
		}
		vec, _ = val.(model.Vector)
		for _, s := range vec {
			name := string(s.Metric["pod"])
			if name == "" {
				name = string(s.Metric["pod_name"])
			}
			if p := f.lookup(name); p != nil && p.variant != "" {
				add(p.variant, learnreplay.EngineConfigFromCache, configLabels(s.Metric))
			}
		}
	}
	return seen, nil
}
