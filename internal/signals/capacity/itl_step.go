package capacity

import (
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/inferenceengine"
)

// ITLStep is how an engine on these params reports its mean ITL
// (domain.ITLStep, read by domain.ReplicaMetrics.ITLPerToken): per token
// already on SGLang, per step on a vLLM engine whose flags speculate, and the
// draft tokens a step proposes at most. Every reader that puts a row's ITL
// per token takes its step from here: the saturation analyzer's line, and the
// floor below the band the planner and the slo analyzer keep. Nil params read
// as an engine that neither speculates nor reports per token.
func (p *EngineParams) ITLStep() domain.ITLStep {
	return domain.ITLStep{
		PerToken:    p != nil && p.Engine == inferenceengine.EngineSGLang,
		Speculates:  p.SpeculatesPerStep(),
		MaxAccepted: p.SpeculativeTokens(),
	}
}
