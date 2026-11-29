package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi/apitest"
)

// timedAPIPost is apiPost with the response's Server-Timing read, and the
// handler's time as its caller saw it.
func timedAPIPost(t *testing.T, h http.Handler, path string, body any) (int, []byte, map[string]apitest.Timing, time.Duration) {
	t.Helper()
	b, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	start := time.Now()
	h.ServeHTTP(rec, req)
	wall := time.Since(start)
	got, _, err := apitest.ParseServerTiming(rec.Header().Get("Server-Timing"))
	require.NoError(t, err)
	return rec.Code, rec.Body.Bytes(), got, wall
}

// accountsFor holds a response's stages to the handler's time: the stages
// and other sum to the total, the total is within 5% of the time the caller
// saw, and the stages named leave less than 5% of it to other. Under 20 ms
// the 5% is a millisecond.
func accountsFor(t *testing.T, what string, got map[string]apitest.Timing, wall time.Duration) {
	t.Helper()
	total := got[whatifapi.StageTotal].Ms
	sum := 0.0
	for name, e := range got {
		if name != whatifapi.StageTotal {
			sum += e.Ms
		}
	}
	assert.InDelta(t, total, sum, 0.001*float64(len(got)), "%s: the stages do not sum to the total", what)
	ms := float64(wall.Microseconds()) / 1000
	slack := max(0.05*ms, 1)
	assert.InDelta(t, ms, total, slack, "%s: total %.3f ms against %.3f ms in the handler", what, total, ms)
	assert.Less(t, got[whatifapi.StageOther].Ms, max(0.05*total, 1), "%s: other is %.3f of %.3f ms: a stage is not named (%v)",
		what, got[whatifapi.StageOther].Ms, total, got)
}

// A source opened on a golden names its passes, and a plan on it its
// pricing, and each accounts for its handler's time.
func TestServerTimingAccountsForTheHandler(t *testing.T) {
	h, _ := servedAPI(t)
	i := slices.IndexFunc(parityCases(), func(c parityCase) bool { return c.golden == "ttft-rate-worked-json" })
	require.GreaterOrEqual(t, i, 0)
	c := parityCases()[i]
	in := whatifapi.InputsRequest{Model: c.model, Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: c.recording}}
	code, body, got, wall := timedAPIPost(t, h, "/v1/inputs", in)
	require.Equal(t, http.StatusOK, code, "%s", body)
	for _, name := range []string{whatifapi.StageVersion, whatifapi.StageSource, whatifapi.StageCheck, whatifapi.StageReplay,
		whatifapi.StageFleets, whatifapi.StageSeries, whatifapi.StageCosts, whatifapi.StageResolve} {
		assert.Contains(t, got, name, "the open names no %s stage", name)
	}
	assert.Equal(t, 1, got[whatifapi.StageReplay].Calls, "one replay per open")
	accountsFor(t, "open", got, wall)
	var doc whatifapi.InputsResponse
	require.NoError(t, json.Unmarshal(body, &doc))

	req := c.plan(0)
	req.InputsID = doc.InputsID
	code, body, got, wall = timedAPIPost(t, h, "/v1/plan", req)
	require.Equal(t, http.StatusOK, code, "%s", body)
	for _, name := range []string{whatifapi.StagePlan, whatifapi.StageCurves, whatifapi.StageLimits, whatifapi.StageCorners} {
		assert.Contains(t, got, name, "the plan names no %s stage", name)
	}
	accountsFor(t, "plan", got, wall)

	// The reopen is a lookup: no pass runs.
	code, _, got, wall = timedAPIPost(t, h, "/v1/inputs", in)
	require.Equal(t, http.StatusOK, code)
	assert.NotContains(t, got, whatifapi.StageReplay, "a reopen replayed")
	accountsFor(t, "reopen", got, wall)
}

// BenchmarkPageSession drives the page's requests in its order
// (apitest.PageSession) on the goldens' worked fleets, on a fresh server
// each iteration, and reports each stage's milliseconds and the curve sets
// and limit entries priced per session. Run with -bench PageSession -v for
// the per-request breakdown of the first iteration.
func BenchmarkPageSession(b *testing.B) {
	for _, c := range []struct{ name, recording, model string }{
		{"ols-sweep", "ols-sweep.jsonl.gz", "model-02"},
		{"throughput-sweep", "throughput-sweep.jsonl.gz", ""},
	} {
		b.Run(c.name, func(b *testing.B) {
			inputs := map[string]any{"source": map[string]any{"kind": whatifapi.SourceRecording, "name": c.recording}}
			if c.model != "" {
				inputs["model"] = c.model
			}
			stages := map[string]float64{}
			curves, limits := 0, 0
			for i := range b.N {
				b.StopTimer()
				h, _ := servedAPI(b)
				b.StartTimer()
				steps, err := apitest.PageSession(h, inputs)
				if err != nil {
					b.Fatal(err)
				}
				for _, s := range steps {
					for name, e := range s.Timing {
						stages[name] += e.Ms
					}
				}
				curves += apitest.Count(steps, whatifapi.StageCurves)
				limits += apitest.Count(steps, whatifapi.StageLimits)
				if i == 0 {
					b.Log("\n" + sessionTable(steps))
				}
			}
			n := float64(b.N)
			for name, ms := range stages {
				b.ReportMetric(ms/n, name+"-ms/op")
			}
			b.ReportMetric(float64(curves)/n, "curves/op")
			b.ReportMetric(float64(limits)/n, "limits/op")
		})
	}
}

// sessionTable is one line per request: its status, wall time and stages.
func sessionTable(steps []apitest.Step) string {
	var sb strings.Builder
	for _, s := range steps {
		fmt.Fprintf(&sb, "%-18s %3d %10.1f ms ", s.Name, s.Status, float64(s.Wall.Microseconds())/1000)
		for _, name := range s.Order {
			e := s.Timing[name]
			if e.Calls > 1 {
				fmt.Fprintf(&sb, " %s=%.1f(x%d)", name, e.Ms, e.Calls)
			} else {
				fmt.Fprintf(&sb, " %s=%.1f", name, e.Ms)
			}
		}
		sb.WriteString("\n")
	}
	return sb.String()
}
