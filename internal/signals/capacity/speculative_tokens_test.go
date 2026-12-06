package capacity

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
)

// SpeculativeTokens reads num_speculative_tokens from the flags as the parser
// stores them, in both vLLM spellings, and gives 0 (no bound) for anything it
// cannot read as a positive integer. The saturation analyzer withholds an ITL
// reading whose accepted count is over it (ev-shindin/llm-scaling-manager#274), so a parser change that
// renamed the stored key would turn that bound off without a word.
func TestSpeculativeTokens(t *testing.T) {
	vllm := func(args ...string) *EngineParams {
		p := ParseEngineArgs(inferenceengine.EngineVLLM, deploymentWithContainers(vllmContainer(
			append([]string{"vllm", "serve", "m"}, args...))))
		return &p
	}
	for _, tc := range []struct {
		name string
		p    *EngineParams
		want int
	}{
		{"json", vllm("--speculative-config", `{"method":"mtp","num_speculative_tokens":3}`), 3},
		{"dotted", vllm("--speculative-config.num_speculative_tokens", "3", "--speculative-config.method", "mtp"), 3},
		{"json zero", vllm("--speculative-config", `{"method":"mtp","num_speculative_tokens":0}`), 0},
		{"json fraction", vllm("--speculative-config", `{"method":"mtp","num_speculative_tokens":2.5}`), 0},
		{"json string", vllm("--speculative-config", `{"method":"mtp","num_speculative_tokens":"3"}`), 0},
		{"json not stated", vllm("--speculative-config", `{"method":"ngram"}`), 0},
		{"malformed json", vllm("--speculative-config", `{"method":`), 0},
		{"dotted zero", vllm("--speculative-config.num_speculative_tokens", "0"), 0},
		{"no speculation", vllm(), 0},
		{"sglang", &EngineParams{Engine: inferenceengine.EngineSGLang, SpeculativeConfig: "num_draft_tokens=4"}, 0},
		{"nil", nil, 0},
	} {
		assert.Equal(t, tc.want, tc.p.SpeculativeTokens(), tc.name)
	}
}

// A launch wrapped in a shell script: the engine runs as bash -c with one
// multi-line script, preamble lines first, then vllm serve with one flag group
// per continued line and --speculative-config in the middle of a line, after
// other flags. The parser reads K from it. A capture that filed K = 0 for such
// an engine did so because it reads no Deployment (whatifsource reads the
// spec-decode counters instead), not because the parser misses this shape;
// this pins that.
func TestSpeculativeTokensShellWrappedLaunch(t *testing.T) {
	script := `. /shared-config/env.sh
( cd /model-cache/$MODEL_PATH && echo 'abc  config.json' | sha256sum -c --quiet - ) || { echo "refusing to start"; exit 1; }
vllm serve /model-cache/$MODEL_PATH \
--host 0.0.0.0 \
--served-model-name $MODEL_NAME \
--max-model-len 16384 \
--max-num-seq 256 \
--max-num-batched-tokens 8192 \
--kv-transfer-config '{"kv_connector":"NixlConnector", "kv_role":"kv_both"}' \
--kv-cache-metrics --kv-cache-metrics-sample 0.05 --disable-uvicorn-access-log \
--speculative-config '{"method":"mtp","num_speculative_tokens":3}' --trust-remote-code --custom-histogram-buckets '{"inter_token_latency":[0.002,0.005,0.01,0.02,0.05,0.1]}' --disable-access-log-for-endpoints=/health,/metrics \
--no-enable-prefix-caching \
--no-disable-hybrid-kv-cache-manager`
	c := vllmContainer([]string{"/bin/bash", "-c"})
	c.Args = []string{script}
	st := deploymentWithContainers(c)
	p := ParseEngineArgs(inferenceengine.Detect(st), st)

	assert.Equal(t, inferenceengine.EngineVLLM, p.Engine)
	assert.Equal(t, `{"method":"mtp","num_speculative_tokens":3}`, p.SpeculativeConfig)
	assert.Equal(t, 3, p.SpeculativeTokens())
	assert.Equal(t, int64(16384), p.MaxModelLen)
	assert.True(t, p.PrefixCachingDisabled)
	assert.Equal(t, "NixlConnector", p.KVConnector)
}
