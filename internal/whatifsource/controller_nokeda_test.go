package whatifsource

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource/promtest"
)

// Without KEDA (passive mode, issue #487) there is no ScaledObject and no
// HPA: the controller registers the labelled workload itself
// (registry.WorkloadSource) and names the variant by the workload, so it
// publishes its figures under the Deployment's own name, passive. The
// capture finds no HPA and matches the figures by that name.
func TestCapture_AKEDALessControllersFiguresReachTheDeploymentsVariant(t *testing.T) {
	_, raw := loadKindSeries(t)
	target := raw["kube_horizontalpodautoscaler_info"][0].labels["scaletargetref_name"]
	// The KEDA-less install: the same controller series, named by the
	// workload and passive, and no HPA for kube-state-metrics to export.
	for _, s := range ControllerSeries {
		for i := range raw[s] {
			raw[s][i].labels[constants.LabelVariantName] = target
			raw[s][i].labels[constants.LabelMode] = "passive"
		}
	}
	require.NotEmpty(t, raw[constants.LLMSMReplicasSuggested], "premise: the controller published X")
	srv := promtest.New()
	defer srv.Close()
	got, scaler := serveKindSeries(t, srv, raw)
	require.Equal(t, target, got)
	require.NotEqual(t, target, scaler, "premise: the fixture's HPA names the ScaledObject")
	k := KSMQueries(testNS)
	srv.Set(k.HPAInfo)
	srv.Set(k.HPALabels)

	opts := Options{Prometheus: apiFor(t, srv), Namespace: testNS, From: t0, To: t0.Add(2 * 15 * time.Second),
		Step: 15 * time.Second, KubeStateMetrics: true}
	d, sum := capture(t, opts)
	require.Len(t, d.window.Variants, 1)
	require.Equal(t, target, d.window.Variants[0].Name)
	require.Len(t, d.cycles, 3)
	with := 0
	for _, c := range d.cycles {
		for _, s := range c.Input.VariantStates {
			if s.VariantName == target && s.Controller != nil && s.Controller.SuggestedSet && s.Controller.ProvidedSet {
				with++
			}
		}
	}
	assert.Equal(t, 3, with, "every cycle carries the controller's reading")
	want := []learnreplay.CaptureScaler{{Name: target, Variant: target, By: matchedByName, Steps: 3}}
	assert.Equal(t, want, d.window.ControllerVariants)
	assert.Equal(t, want, sum.ControllerVariants)
}
