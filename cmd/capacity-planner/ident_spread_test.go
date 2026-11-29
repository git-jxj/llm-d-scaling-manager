package main

import (
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// backtest takes --rank-mixture-ident-spread only with the model whose
// spread it rules, --experimental-ttft=v2, and refuses it otherwise as a
// usage error. An accepted line is stopped at the next check, which refuses
// --recording with --fit, so no backtest runs.
func TestBacktest_IdentSpreadFlag(t *testing.T) {
	const refused = "--rank-mixture-ident-spread is a rule of the rank mixture's spread: give it with --experimental-ttft=v2"
	const split = "--recording splits one recording; --fit and --test name two: give one way"
	ident := "--" + rankMixtureIdentSpreadFlag
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--experimental-ttft=v2", ident}, split},
		{[]string{"--experimental-ttft=v2", "--" + rankMixtureMinFitWindowFlag, "2h", ident}, split},
		{[]string{"--experimental-ttft=v2", "--rank-mixture-fit-steps", ident}, split},
		{[]string{ident}, refused},
		{[]string{"--experimental-ttft", ident}, refused},
		{[]string{"--experimental-ttft=v2nl-line", ident}, refused},
	} {
		args := append([]string{"backtest", "--recording", "r.jsonl.gz", "--fit", "f.jsonl.gz"}, c.args...)
		err := run(context.Background(), args, io.Discard, io.Discard)
		require.Error(t, err, "%v", c.args)
		assert.Equal(t, 2, exitCode(err), "%v", c.args)
		assert.Contains(t, err.Error(), c.want, "%v", c.args)
	}
}

// The flag reaches the request; without it the request asks nothing of the
// rule.
func TestBacktest_IdentSpreadFlagReachesTheRequest(t *testing.T) {
	for _, on := range []bool{false, true} {
		f := backtestFlags{rankMixtureTTFT: true, rankMixtureIdentSpread: on}
		var req whatifapi.BacktestRequest
		f.rankMixtureRequest(&req, &whatifapi.Resolved{})
		assert.Equal(t, on, req.RankMixtureIdentSpread)
	}
}
