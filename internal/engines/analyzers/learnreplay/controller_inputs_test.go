package learnreplay

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
)

// The reader yields every cycle of the model, in order, at the times the
// series reads, each with the policy it ran under; the learned state a
// controller restored rides the cycle after it, and only there.
func TestControllerInputs_EveryCycleOnceWithItsRestores(t *testing.T) {
	for fixture, q := range map[string]StateQuery{"ols-sweep": {}, acceptanceGolden: {Namespace: "ns-01", ModelID: "model-01"}} {
		t.Run(fixture, func(t *testing.T) {
			rec := readGoldenRecording(t, fixture)
			series, err := Series(rec, q, SeriesVariants{})
			require.NoError(t, err)
			require.NotEmpty(t, series, "premise: the golden has cycles")
			_, restores := startAndRestores(t, rec)

			c, err := OpenControllerInputs(BytesSource(rec), q)
			require.NoError(t, err)
			defer func() { _ = c.Close() }()
			n, restored := 0, 0
			for {
				in, ok, err := c.Next()
				require.NoError(t, err)
				if !ok {
					break
				}
				require.Less(t, n, len(series))
				assert.Equal(t, n+1, in.Cycle)
				assert.True(t, in.At.Equal(series[n].At), "cycle %d at %s, the series at %s", in.Cycle, in.At, series[n].At)
				_, isPolicy := in.Input.Config.(*config.ScalingPolicy)
				assert.True(t, isPolicy, "cycle %d carries its policy", in.Cycle)
				restored += len(in.Restored)
				n++
			}
			assert.Equal(t, len(series), n)
			t.Logf("%s: %d cycles, %d restores read (%d recorded)", fixture, n, restored, restores["saturation.RestoreLearnedState"])
			assert.LessOrEqual(t, restored, restores["saturation.RestoreLearnedState"])
			if fixture == acceptanceGolden {
				assert.Positive(t, restored, "the acceptance run restores learned state before its cycles")
			}
			_, ok, err := c.Next()
			assert.False(t, ok)
			assert.NoError(t, err)
		})
	}
}

// acceptanceGolden is the golden whose run restores learned state.
const acceptanceGolden = "acceptance"
