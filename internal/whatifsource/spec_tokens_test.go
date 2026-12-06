package whatifsource

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/capacity"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource/promtest"
)

const testPrefillPod = "m-pre-1a2b-y1"

// specFleet is a decode Pod and a prefill Pod, and their spec-decode counters
// over four steps: per step, drafts and draft tokens per Pod, and the
// positions each Pod's accepted-token counter has. A Pod with zero drafts
// exports none of the three.
type specPod struct {
	pod                 string
	drafts, draftTokens float64
	positions           int
}

func specFleet(t *testing.T, pods ...specPod) (*promtest.Server, Options) {
	t.Helper()
	srv := promtest.New()
	baseFleet(t, srv, testPod)
	baseFleet(t, srv, testPrefillPod)
	for _, p := range pods {
		if p.drafts == 0 {
			continue
		}
		srv.Add(specCountsQuery(specDraftsSeries, testNS), rising(podLabels(p.pod), 1000, p.drafts))
		srv.Add(specCountsQuery(specDraftTokensSeries, testNS), rising(podLabels(p.pod), 3000, p.draftTokens))
		for i := range p.positions {
			srv.Add(specCountsQuery(specPerPosSeries, testNS, specPositionLabel),
				rising(podLabels(p.pod, specPositionLabel, strconv.Itoa(i)), 0, p.drafts/float64(i+2)))
		}
	}
	opts := roleOfOpts(t, srv, "decode=app=m-dec", "prefill=app=m-pre")
	opts.To = t0.Add(4 * 15 * time.Second)
	return srv, opts
}

// variantNamed is the capture's variant name.
func variantNamed(t *testing.T, variants []learnreplay.CaptureVariant, name string) learnreplay.CaptureVariant {
	t.Helper()
	for _, v := range variants {
		if v.Name == name {
			return v
		}
	}
	require.Failf(t, "no variant", "%s", name)
	return learnreplay.CaptureVariant{}
}

// An engine that ran MTP with K = 3 (decode) and K = 1 (prefill), captured with
// no --engine-args: each variant is filed with its own K, read from its own
// Pods' counters, and a flag names each. Before the fix both were filed with
// no speculative configuration (K = 0).
func TestCapture_FilesSpeculativeTokensFromEachVariantsCounters(t *testing.T) {
	srv, opts := specFleet(t,
		specPod{pod: testPod, drafts: 100, draftTokens: 300, positions: 3},
		specPod{pod: testPrefillPod, drafts: 10, draftTokens: 10, positions: 1})
	defer srv.Close()
	_, sum := capture(t, opts)

	dec := variantNamed(t, sum.Variants, "m-dec")
	assert.Equal(t, `{"num_speculative_tokens":3}`, dec.Params.SpeculativeConfig)
	assert.Equal(t, 3, dec.Params.SpeculativeTokens())
	pre := variantNamed(t, sum.Variants, "m-pre")
	assert.Equal(t, `{"num_speculative_tokens":1}`, pre.Params.SpeculativeConfig)
	assert.Equal(t, 1, pre.Params.SpeculativeTokens())
	assert.Contains(t, sum.Flags, fmt.Sprintf(FlagSpecTokensFromCounters, "m-dec", 3, `{"num_speculative_tokens":3}`))
	assert.Contains(t, sum.Flags, fmt.Sprintf(FlagSpecTokensFromCounters, "m-pre", 1, `{"num_speculative_tokens":1}`))
}

// Counters that do not read as one K file nothing and say why: a ratio that is
// not a whole number of tokens, and a ratio whose positions disagree.
func TestCapture_SpecCountersThatReadNoKFileNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		pod  specPod
		why  string
	}{
		{"not whole", specPod{pod: testPod, drafts: 100, draftTokens: 250, positions: 3},
			"draft tokens over drafts is 2.5, not a whole number of tokens"},
		{"positions", specPod{pod: testPod, drafts: 100, draftTokens: 300, positions: 2},
			"draft tokens over drafts is 3, but the accepted-token counter has 2 positions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, opts := specFleet(t, tc.pod)
			defer srv.Close()
			_, sum := capture(t, opts)

			assert.Empty(t, variantNamed(t, sum.Variants, "m-dec").Params.SpeculativeConfig)
			assert.Contains(t, sum.Flags, fmt.Sprintf(FlagSpecTokensUnread, "m-dec", tc.why))
		})
	}
}

// NEG: a fleet with no spec-decode counters is filed with no speculative
// configuration and no flag about one.
func TestCapture_NoSpecCountersFileNoSpeculation(t *testing.T) {
	srv, opts := specFleet(t)
	defer srv.Close()
	_, sum := capture(t, opts)

	for _, v := range sum.Variants {
		assert.Empty(t, v.Params.SpeculativeConfig, v.Name)
	}
	for _, f := range sum.Flags {
		assert.NotContains(t, f, "spec-decode", "no counters, no flag")
	}
}

// A variant whose flags state a speculative configuration keeps it, whatever
// its counters read.
func TestCapture_FlagsSpeculativeConfigWins(t *testing.T) {
	srv, opts := specFleet(t, specPod{pod: testPod, drafts: 100, draftTokens: 200, positions: 2})
	defer srv.Close()
	opts.EngineArgs = []string{"--speculative-config", `{"method":"mtp","num_speculative_tokens":4}`}
	_, sum := capture(t, opts)

	dec := variantNamed(t, sum.Variants, "m-dec")
	assert.Equal(t, 4, dec.Params.SpeculativeTokens())
	for _, f := range sum.Flags {
		assert.NotContains(t, f, "spec-decode", "the flags state it: no flag")
	}
}

// A failed counter query is not the capture's failure: no K is read, and a
// flag says the counters were unreadable.
func TestCapture_AFailedSpecQueryDoesNotFailTheCapture(t *testing.T) {
	srv, opts := specFleet(t, specPod{pod: testPod, drafts: 100, draftTokens: 300, positions: 3})
	defer srv.Close()
	srv.Fail(specCountsQuery(specDraftTokensSeries, testNS), "too many samples")
	_, sum := capture(t, opts)

	assert.Empty(t, variantNamed(t, sum.Variants, "m-dec").Params.SpeculativeConfig)
	found := false
	for _, f := range sum.Flags {
		found = found || strings.HasPrefix(f, "spec-decode counters unreadable")
	}
	assert.True(t, found, "flags: %v", sum.Flags)
}

// specTokensOf at its edges, and applySpecTokens on an SGLang variant.
func TestSpecTokensOf(t *testing.T) {
	pos := func(n int) map[string]bool {
		out := map[string]bool{}
		for i := range n {
			out[strconv.Itoa(i)] = true
		}
		return out
	}
	for _, tc := range []struct {
		name string
		c    *specCounts
		k    int
		ok   bool
		why  bool
	}{
		{"nil", nil, 0, false, false},
		{"no drafts", &specCounts{positions: pos(3)}, 0, false, false},
		{"three", &specCounts{drafts: 25525307, draftTokens: 76575921, positions: pos(3)}, 3, true, false},
		{"within tolerance", &specCounts{drafts: 1000, draftTokens: 3000.5, positions: pos(3)}, 3, true, false},
		{"outside tolerance", &specCounts{drafts: 1000, draftTokens: 3002, positions: pos(3)}, 0, false, true},
		{"below one", &specCounts{drafts: 1000, draftTokens: 400, positions: pos(0)}, 0, false, true},
	} {
		k, why, ok := specTokensOf(tc.c)
		assert.Equal(t, tc.k, k, tc.name)
		assert.Equal(t, tc.ok, ok, tc.name)
		assert.Equal(t, tc.why, why != "", tc.name)
	}

	sg := []learnreplay.CaptureVariant{{Name: "s", Params: capacity.EngineParams{Engine: inferenceengine.EngineSGLang}}}
	assert.Empty(t, applySpecTokens(sg, map[string]*specCounts{"s": {drafts: 10, draftTokens: 30, positions: pos(3)}}))
	assert.Empty(t, sg[0].Params.SpeculativeConfig, "SGLang is never filed from vLLM's counters")
}
