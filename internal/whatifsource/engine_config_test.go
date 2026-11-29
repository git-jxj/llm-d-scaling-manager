package whatifsource

import (
	"bytes"
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/collector/registration"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/learnreplay"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifsource/promtest"
)

// detailSteps is the steps of the engine-detail fixture: t0 to t0+45s.
const detailSteps = 4

// detailFleet is one decode Pod with its row's two series, and with withDetail
// the series the engine-detail option reads: the three timing histograms, a
// controller's llmsm_engine_config whose batch cap changes after the second
// step (scraped without honorLabels, so the variant's namespace is
// exported_namespace), another namespace's series that must not be read, and
// vLLM's cache_config_info.
func detailFleet(t *testing.T, withDetail bool) *promtest.Server {
	t.Helper()
	srv := promtest.New()
	baseFleet(t, srv, testPod)
	if !withDetail {
		return srv
	}
	for _, q := range []string{registration.QueryPrefillTimeBuckets, registration.QueryDecodeTimeBuckets,
		registration.QueryKVTransferTimeBuckets} {
		srv.Add(promQL(t, q),
			promtest.Const(podLabels(testPod, "le", "0.1"), 2),
			promtest.Const(podLabels(testPod, "le", "+Inf"), 3))
	}
	controller := func(seqs string, during func(time.Time) bool, ns string) promtest.Series {
		return promtest.Series{Labels: map[string]string{
			"namespace": "scaling-manager-system", "exported_namespace": ns, "pod": "controller-0", "instance": "10.0.0.9:8443",
			"model_name": testModel, "variant_name": "m-dec", "accelerator": "H100", "gpus": "2",
			"effective_max_batched_tokens": "8192", "max_num_seqs": seqs, "tensor_parallel_size": "2",
			"pipeline_parallel_size": "1", "data_parallel_size": "1", "expert_parallel": "false",
			"kv_cache_dtype": "fp8", "kv_connector": "NixlConnector",
		}, Value: func(at time.Time) (float64, bool) { return 1, during(at) }}
	}
	early := func(at time.Time) bool { return at.Before(t0.Add(30 * time.Second)) }
	late := func(at time.Time) bool { return !early(at) }
	always := func(time.Time) bool { return true }
	srv.Add(engineConfigQuery(testNS), controller("256", early, testNS), controller("512", late, testNS),
		controller("1", always, "other"))
	srv.Add(cacheConfigQuery(testNS), promtest.Const(podLabels(testPod, "engine", "0", "block_size", "16",
		"cache_dtype", "fp8", "num_gpu_blocks", "1000", "enable_prefix_caching", "True"), 1))
	return srv
}

func detailOpts(t *testing.T, srv *promtest.Server, on bool) Options {
	opts := roleOfOpts(t, srv)
	opts.To = t0.Add((detailSteps - 1) * 15 * time.Second)
	opts.RecordEngineDetail = on
	return opts
}

// With the option, every row carries the timing histograms, the start line
// names SchemaTimings, and the window line records each configuration once
// per change, with the scrape's and the variant's own labels left out.
func TestCapture_EngineDetailRecordsTimingsAndConfigOncePerChange(t *testing.T) {
	srv := detailFleet(t, true)
	defer srv.Close()
	d, sum := capture(t, detailOpts(t, srv, true))

	assert.Equal(t, learnrec.SchemaTimings, d.start.Schema)
	require.Len(t, d.cycles, detailSteps)
	want := []domain.LatencyBucket{{UpperBound: 0.1, Rate: 2}, {UpperBound: math.Inf(1), Rate: 3}}
	for i, c := range d.cycles {
		require.Len(t, c.Input.ReplicaMetrics, 1)
		row := c.Input.ReplicaMetrics[0]
		assert.Equal(t, want, row.PrefillTimeBuckets, "cycle %d", i)
		assert.Equal(t, want, row.DecodeTimeBuckets, "cycle %d", i)
		assert.Equal(t, want, row.KVTransferTimeBuckets, "cycle %d", i)
	}

	steps := func(i int) time.Time { return t0.Add(time.Duration(i) * 15 * time.Second) }
	cfg := func(seqs string) map[string]string {
		return map[string]string{"accelerator": "H100", "gpus": "2", "effective_max_batched_tokens": "8192",
			"max_num_seqs": seqs, "tensor_parallel_size": "2", "pipeline_parallel_size": "1", "data_parallel_size": "1",
			"expert_parallel": "false", "kv_cache_dtype": "fp8", "kv_connector": "NixlConnector"}
	}
	assert.Equal(t, []learnreplay.CaptureEngineConfig{
		{ModelID: testModel, Variant: "m-dec", Source: learnreplay.EngineConfigFromController, From: steps(0), To: steps(1),
			Labels: cfg("256")},
		{ModelID: testModel, Variant: "m-dec", Source: learnreplay.EngineConfigFromController, From: steps(2), To: steps(3),
			Labels: cfg("512")},
		{ModelID: testModel, Variant: "m-dec", Source: learnreplay.EngineConfigFromCache, From: steps(0), To: steps(3),
			Labels: map[string]string{"block_size": "16", "cache_dtype": "fp8", "num_gpu_blocks": "1000",
				"enable_prefix_caching": "True"}},
	}, d.window.EngineConfigs)
	assert.Equal(t, 3, sum.EngineConfigs)

	// The generated recording carries the schema and the histograms.
	rep, err := learnreplay.Replay(context.Background(), d.raw, learnreplay.Options{Mode: learnreplay.Generate})
	require.NoError(t, err)
	read, err := learnrec.Read(rep.Recording)
	require.NoError(t, err)
	var start learnrec.Start
	require.NoError(t, read.Events[0].DecodeData(&start))
	assert.Equal(t, learnrec.SchemaTimings, start.Schema)
	assert.Contains(t, string(rep.Recording), `"PrefillTimeBuckets":`)
}

// Without the option a capture neither asks the detail's queries nor writes
// any of it: the same window captures to the same bytes whether or not the
// cluster exports the series, and names no schema.
func TestCapture_EngineDetailOffIsByteIdentical(t *testing.T) {
	with := detailFleet(t, true)
	defer with.Close()
	without := detailFleet(t, false)
	defer without.Close()
	var a, b bytes.Buffer
	_, err := Capture(context.Background(), detailOpts(t, with, false), &a)
	require.NoError(t, err)
	_, err = Capture(context.Background(), detailOpts(t, without, false), &b)
	require.NoError(t, err)
	rawA, rawB := gunzip(t, a.Bytes()), gunzip(t, b.Bytes())
	require.NotEmpty(t, rawA)
	assert.Equal(t, string(rawB), string(rawA), "an option that is off changes nothing")
	for _, name := range []string{"PrefillTimeBuckets", "DecodeTimeBuckets", "KVTransferTimeBuckets", "EngineConfigs", `"Schema"`} {
		assert.NotContains(t, string(rawA), name)
	}
	detail := []string{engineConfigQuery(testNS), cacheConfigQuery(testNS)}
	for _, q := range []string{registration.QueryPrefillTimeBuckets, registration.QueryDecodeTimeBuckets,
		registration.QueryKVTransferTimeBuckets} {
		detail = append(detail, promQL(t, q))
	}
	asked := with.Queries()
	require.NotEmpty(t, asked)
	for _, q := range detail {
		assert.NotContains(t, asked, q, "option off: the detail's query was asked")
	}

	// The control: with the option, every one of them is asked.
	on := detailFleet(t, true)
	defer on.Close()
	_, err = Capture(context.Background(), detailOpts(t, on, true), &bytes.Buffer{})
	require.NoError(t, err)
	for _, q := range detail {
		assert.Contains(t, on.Queries(), q, "option on: the detail's query was not asked")
	}
}

// A newer reader refuses a capture of a schema newer than its own, by name.
func TestGenerate_RefusesANewerSchema(t *testing.T) {
	srv := detailFleet(t, false)
	defer srv.Close()
	d, _ := capture(t, detailOpts(t, srv, false))
	head, rest, ok := strings.Cut(string(d.raw), "\n")
	require.True(t, ok)
	read, err := learnrec.Read([]byte(head + "\n"))
	require.NoError(t, err)
	start := d.start
	start.Schema = learnrec.SchemaCurrent + 1
	line, err := learnrec.Marshal(learnrec.Event{Seq: 1, Now: read.Events[0].Now, Kind: learnrec.KindStart, Data: start})
	require.NoError(t, err)
	raw := string(line) + "\n" + rest
	_, err = learnreplay.Replay(context.Background(), []byte(raw), learnreplay.Options{Mode: learnreplay.Generate})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "schema is 3")

	// The control: the capture as written plays.
	_, err = learnreplay.Replay(context.Background(), d.raw, learnreplay.Options{Mode: learnreplay.Generate})
	require.NoError(t, err)
}
