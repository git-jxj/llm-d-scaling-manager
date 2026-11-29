package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// stretchedRecording writes the recording at src with every time in it
// moved k times as far from the first event, and returns its path: the
// same events and figures over a window k times as long. No committed
// recording is a P/D fleet over 12 h or more, the window the provisional
// entry holds; the q32 warm-up stretched 6 times is (2 h 25 m to 14 h 31 m).
func stretchedRecording(t *testing.T, src string, k int) string {
	t.Helper()
	in, err := os.Open(src)
	require.NoError(t, err)
	defer func() { _ = in.Close() }()
	zr, err := gzip.NewReader(in)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "stretched.jsonl.gz")
	out, err := os.Create(path)
	require.NoError(t, err)
	zw := gzip.NewWriter(out)
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	var t0 time.Time
	moved := 0
	for sc.Scan() {
		dec := json.NewDecoder(bytes.NewReader(sc.Bytes()))
		dec.UseNumber()
		var ev map[string]any
		require.NoError(t, dec.Decode(&ev))
		if t0.IsZero() {
			t0, err = time.Parse(time.RFC3339Nano, ev["Now"].(string))
			require.NoError(t, err)
		}
		var n int
		ev = stretchTimes(ev, t0, k, &n).(map[string]any)
		moved += n
		b, err := json.Marshal(ev)
		require.NoError(t, err)
		_, err = zw.Write(append(b, '\n'))
		require.NoError(t, err)
	}
	require.NoError(t, sc.Err())
	require.NoError(t, zw.Close())
	require.NoError(t, out.Close())
	require.Positive(t, moved, "the recording has times to move")
	return path
}

// stretchTimes is v with every non-zero RFC 3339 time in it moved k times
// as far from t0; n counts the times moved.
func stretchTimes(v any, t0 time.Time, k int, n *int) any {
	switch x := v.(type) {
	case map[string]any:
		for key, c := range x {
			x[key] = stretchTimes(c, t0, k, n)
		}
	case []any:
		for i, c := range x {
			x[i] = stretchTimes(c, t0, k, n)
		}
	case string:
		at, err := time.Parse(time.RFC3339Nano, x)
		if err != nil || at.Year() < 2000 {
			return x
		}
		*n++
		return t0.Add(time.Duration(k) * at.Sub(t0)).Format(time.RFC3339Nano)
	}
	return v
}

// The table's own provisional entry, through a command: at-replicas on a
// P/D recording over 12 h prices v2 as shipped (no KV hold, no remainder
// spread, the variant's modes) and TPOT v2, names the class cell and
// says the entry is provisional. The same recording with the entry gone
// is classic, with no models block.
func TestModelByClass_TheProvisionalEntryPricesALongPDWindow(t *testing.T) {
	rec := stretchedRecording(t, q32Recording, 6)
	r, _ := atReplicasOn(t, rec)
	require.NotNil(t, r.Models, "the provisional entry holds the class")
	assert.Contains(t, r.Models.TTFT.Class, "R=pd ")
	assert.Contains(t, r.Models.TTFT.Class, "L=long")
	require.NotNil(t, r.TTFTModel, "the table's TTFT model is fitted")
	assert.Equal(t, string(whatif.QueueRankMixture), r.TTFTModel.Model, "v2 as shipped, not the variant")
	if f := r.TTFTModel.Fit; f != nil {
		assert.Nil(t, f.ZParts, "the variant's parts are not fitted")
		if f.KV != nil {
			assert.Zero(t, f.KV.RhoHold, "no KV hold")
		}
	}
	if r.TTFTModel.Abstained == "" {
		assert.Equal(t, string(whatif.QueueRankMixture), r.Models.TTFT.Model)
		assert.True(t, r.Models.TTFT.Provisional)
		assert.Contains(t, r.Models.TTFT.Reason, "v2 for class cell R=pd,L=long (provisional: DEV evidence")
	} else {
		assert.Equal(t, "classic: v2 abstained ("+r.TTFTModel.Abstained+")", r.Models.TTFT.Reason)
	}
	require.NotNil(t, r.TPOTModel, "the table's TPOT model is fitted")
	if r.TPOTModel.Abstained == "" {
		assert.Equal(t, whatif.TPOTRenewalLognormal, r.Models.TPOT.Model)
		assert.True(t, r.Models.TPOT.Provisional)
	}

	withTable(t, nil)
	classic, m := atReplicasOn(t, rec)
	assert.NotContains(t, m, "models", "with no entry the class is classic")
	assert.Nil(t, classic.TTFTModel)
	assert.Nil(t, classic.TPOTModel)
}

// v2table earns the P/D class v2 as shipped and TPOT v2.
var v2table = []whatif.ClassModels{{Cell: whatif.MustClassCell("R=pd"), TTFT: string(whatif.QueueRankMixture),
	TPOT: whatif.TPOTRenewalLognormal, Evidence: "test"}}

// A model the table chose sees the server's --rank-mixture-min-fit-window
// and --tpot-dist-min-fit-steps on /v1/backtest, as a model a request asks
// does: on the q32 warm-up split in half (a fit window near 72 minutes,
// under both defaults) the chosen models fit on the server's settings and
// price what the asked ones price. Without the settings, the same models
// fit on the defaults: the rank mixture reads no shortest window and the
// TPOT distribution no fewest steps.
func TestModelByClass_ServerFitDefaultsReachTheTablesModel(t *testing.T) {
	withTable(t, v2table)
	server := serveFlags{rankMixtureFit: rankMixtureFit{minFitWindow: time.Hour}, tpotFit: tpotDistFit{minFitSteps: 8}}
	chosen := servedV2Backtest(t, server, "", "")
	require.NotNil(t, chosen.Models)
	assert.False(t, chosen.Models.TTFT.Asked, "the table chose the models")
	require.NotNil(t, chosen.RankMixture)
	require.NotNil(t, chosen.TPOTDistribution)
	assert.Equal(t, time.Hour.String(), chosen.RankMixture.MinFitWindow, "the server's shortest fit window (abstained: %q)",
		chosen.RankMixture.Abstained)
	assert.Equal(t, 8, chosen.TPOTDistribution.MinFitSteps, "the server's fewest fit steps (abstained: %q)",
		chosen.TPOTDistribution.Abstained)

	asked := servedV2Backtest(t, server, string(whatif.QueueRankMixture), whatif.TPOTRenewalLognormal)
	require.NotNil(t, asked.RankMixture)
	require.NotNil(t, asked.TPOTDistribution)
	assert.Equal(t, *asked.RankMixture, *chosen.RankMixture, "the chosen TTFT model fits as the asked one")
	assert.Equal(t, *asked.TPOTDistribution, *chosen.TPOTDistribution, "the chosen TPOT model fits as the asked one")

	plain := servedV2Backtest(t, serveFlags{}, "", "")
	require.NotNil(t, plain.RankMixture)
	require.NotNil(t, plain.TPOTDistribution)
	assert.Empty(t, plain.RankMixture.MinFitWindow, "no server window: the default")
	assert.Zero(t, plain.TPOTDistribution.MinFitSteps, "no server steps: the default")
}

// "off" on /v1/backtest, and =off on the backtest command, price the
// classic models over a table that holds the class, and answer the bytes
// an empty table answers: no models block.
func TestModelByClass_BacktestOffOverridesTheTable(t *testing.T) {
	withTable(t, v2table)
	off := servedV2Backtest(t, serveFlags{}, whatif.ModelOff, whatif.ModelOff)
	assert.Nil(t, off.RankMixture, "off: no TTFT model")
	assert.Nil(t, off.TPOTDistribution, "off: no TPOT model")
	assert.Nil(t, off.Models, "both classic: no models block")
	ttftOff := servedV2Backtest(t, serveFlags{}, whatif.ModelOff, "")
	assert.Nil(t, ttftOff.RankMixture, "off on TTFT alone")
	assert.NotNil(t, ttftOff.TPOTDistribution, "the TPOT model the class earns")
	require.NotNil(t, ttftOff.Models)
	assert.Equal(t, "classic, asked", ttftOff.Models.TTFT.Reason)

	args := []string{"backtest", "--recording", q32Recording, "--split", "50%", "--arrival-cv2", "1", "-o", "json"}
	cliOff, _ := runCmd(t, append(slices.Clone(args), "--"+experimentalTTFTFlag+"=off", "--"+experimentalTPOTFlag+"=off")...)
	assert.NotContains(t, cliOff, `"rankMixture"`)
	assert.NotContains(t, cliOff, `"models"`)

	withTable(t, nil)
	empty := servedV2Backtest(t, serveFlags{}, "", "")
	assert.Equal(t, empty, off, "off answers what the empty table answers")
	cliEmpty, _ := runCmd(t, args...)
	assert.Equal(t, cliEmpty, cliOff, "=off answers the empty table's bytes")
	assert.True(t, strings.HasPrefix(cliOff, "{"), cliOff)
}
