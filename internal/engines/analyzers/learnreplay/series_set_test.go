package learnreplay

import (
	"cmp"
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/saturation"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/whatif"
)

// The series a replay collects in its own pass (StatesRead, SeriesSet) are
// the ones each reader's own pass reads, for every pair of variants the set
// holds, on every golden recording and every model in it; the states are
// StatesFrom's, the early ones included. A name seen late is
// TestSeriesSetCopiesTheSeriesOfANameSeenLate's.
func TestStatesReadCollectsEveryReadersSeries(t *testing.T) {
	dirs, err := os.ReadDir(goldenDir)
	require.NoError(t, err)
	want := SeriesWant{Latency: true, Mixture: true, Decode: true}
	also := func(cycle int) []int { return []int{cycle / 3, cycle / 2} }
	checked := 0
	for _, d := range dirs {
		path := filepath.Join(goldenDir, d.Name(), RecordingName)
		if _, err := os.Stat(path); err != nil {
			continue
		}
		rec := readGoldenRecording(t, d.Name())
		src := BytesSource(rec)
		for _, id := range analyzedModels(t, rec) {
			t.Run(d.Name()+"/"+id[1], func(t *testing.T) {
				q := StateQuery{Namespace: id[0], ModelID: id[1]}
				stOwn, earlyOwn, errOwn := StatesFrom(context.Background(), src, Options{}, q, also)
				st, early, set, err := StatesRead(context.Background(), src, Options{}, q, also, ReadOptions{Series: &want})
				if errOwn != nil {
					assert.EqualError(t, err, errOwn.Error())
					return
				}
				require.NoError(t, err)
				assert.Equal(t, stOwn, st, "the state")
				assert.Equal(t, earlyOwn, early, "the early states")
				require.NotNil(t, set)
				if set.over {
					_, ok := set.pair(SeriesVariants{})
					assert.False(t, ok, "a set past its bound holds a pair")
					return
				}
				for v := range set.pairs {
					if v.Prefill == unseenPrefill || v.Decode == unseenDecode {
						continue
					}
					samples, latency, ok, err := set.Series(v)
					require.True(t, ok)
					require.NoError(t, err)
					ownSamples, ownLatency, err := SeriesWithLatencyFrom(src, q, v)
					require.NoError(t, err)
					assert.Equal(t, ownSamples, samples, "%+v: the series", v)
					assert.Equal(t, ownLatency, latency, "%+v: the latency", v)
					mixture, ok, err := set.Mixture(v)
					require.True(t, ok)
					require.NoError(t, err)
					ownMixture, err := MixtureSeriesFrom(src, q, v)
					require.NoError(t, err)
					assert.Equal(t, ownMixture, mixture, "%+v: the rank mixture", v)
					decode, ok, err := set.Decode(v)
					require.True(t, ok)
					require.NoError(t, err)
					ownDecode, err := DecodeSeriesFrom(src, q, v)
					require.NoError(t, err)
					assert.Equal(t, ownDecode, decode, "%+v: the decode series", v)
					checked++
				}
				_, ok := set.pair(SeriesVariants{Prefill: "no-such-variant", Decode: "no-such-variant"})
				assert.False(t, ok, "a pair of names the recording never gave")
			})
		}
	}
	t.Logf("%d pairs compared", checked)
	assert.Positive(t, checked, "pairs compared")
}

// A name first seen after the first cycle takes the series of the name not
// yet seen on its side, and goes on as a name seen from the start would:
// each of the set's pairs is the readers' own series of the same inputs, on
// a P/D golden whose prefill and decode variants are each called by another
// name for the first part of the recording (no golden has one that appears
// late).
func TestSeriesSetCopiesTheSeriesOfANameSeenLate(t *testing.T) {
	read, err := learnrec.Read(readGoldenRecording(t, "pd-restart"))
	require.NoError(t, err)
	type cycle struct {
		in domain.AnalyzerInput
		ev learnrec.RawEvent
	}
	var cycles []cycle
	for _, ev := range read.Events {
		if ev.Kind != saturation.KindAnalyze {
			continue
		}
		var d saturation.AnalyzeEvent
		require.NoError(t, ev.DecodeData(&d))
		in, err := decodeInput(d.Input)
		require.NoError(t, err)
		cycles = append(cycles, cycle{in, ev})
	}
	require.NotEmpty(t, cycles)
	ns, model := cycles[0].in.Namespace, cycles[0].in.ModelID
	renamed := map[string]bool{}
	rename := func(in *domain.AnalyzerInput, role, suffix string) {
		vs := slices.Clone(in.VariantStates)
		names := map[string]bool{}
		for i := range vs {
			if (domain.CanonicalRole(vs[i].Role) == domain.RolePrefill) == (role == domain.RolePrefill) {
				names[vs[i].VariantName] = true
				renamed[role] = true
				vs[i].VariantName += suffix
			}
		}
		rows := slices.Clone(in.ReplicaMetrics)
		for i := range rows {
			if names[rows[i].VariantName] {
				rows[i].VariantName += suffix
			}
		}
		in.VariantStates, in.ReplicaMetrics = vs, rows
	}
	for i := range cycles {
		if i < len(cycles)/3 {
			rename(&cycles[i].in, domain.RolePrefill, "-before")
		}
		if i < len(cycles)/2 {
			rename(&cycles[i].in, domain.RoleDecode, "-before")
		}
	}
	require.True(t, renamed[domain.RolePrefill] && renamed[domain.RoleDecode], "the golden has a prefill and a decode variant")
	set := newSeriesSet(ns, model, SeriesWant{Latency: true, Mixture: true, Decode: true})
	for _, c := range cycles {
		set.observe(c.in, c.ev.Now)
	}
	require.False(t, set.over)
	compared := 0
	for v := range set.pairs {
		if v.Prefill == unseenPrefill || v.Decode == unseenDecode {
			continue
		}
		var samples []CycleSample
		var latency []CycleLatency
		var mixture []whatif.MixtureCycle
		var decode []whatif.DecodeCycle
		for _, c := range cycles {
			if c.in.Namespace != ns || c.in.ModelID != model {
				continue
			}
			samples = append(samples, sampleOf(c.in, c.ev.Now, v))
			latency = append(latency, latencyOf(c.in, c.ev.Now, v))
			mixture = append(mixture, mixtureCycleOf(c.in, c.ev.Now, v))
			decode = append(decode, decodeCycleOf(c.in, c.ev.Now, v))
		}
		gotSamples, gotLatency, ok, err := set.Series(v)
		require.True(t, ok)
		require.NoError(t, err)
		assert.Equal(t, samples, gotSamples, "%+v: the series", v)
		assert.Equal(t, latency, gotLatency, "%+v: the latency", v)
		gotMixture, _, _ := set.Mixture(v)
		assert.Equal(t, mixture, gotMixture, "%+v: the rank mixture", v)
		gotDecode, _, _ := set.Decode(v)
		assert.Equal(t, decode, gotDecode, "%+v: the decode series", v)
		compared++
	}
	// "" and each prefill name, by each decode name: two of each side.
	assert.Equal(t, 3*2, compared, "the pairs held: %v", slices.Collect(maps.Keys(set.pairs)))
}

// analyzedModels is every namespace and model rec's saturation Analyze
// events name, sorted.
func analyzedModels(t *testing.T, rec []byte) [][2]string {
	t.Helper()
	read, err := learnrec.Read(rec)
	require.NoError(t, err)
	var out [][2]string
	for _, ev := range read.Events {
		if ev.Kind != saturation.KindAnalyze {
			continue
		}
		id, err := analyzedModel(ev.Data)
		require.NoError(t, err)
		if k := [2]string{id.Namespace, id.ModelID}; !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	slices.SortFunc(out, func(a, b [2]string) int { return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1])) })
	return out
}

// The analyzers do not write into the input they are given: after the
// replay applied each saturation Analyze, the input it decoded once
// (replayer.analyzedOf), which the state read at the cycle and the series
// read too, is the input decoded afresh, on every golden recording.
func TestReplayLeavesTheInputItDecoded(t *testing.T) {
	dirs, err := os.ReadDir(goldenDir)
	require.NoError(t, err)
	compared := 0
	for _, d := range dirs {
		if _, err := os.Stat(filepath.Join(goldenDir, d.Name(), RecordingName)); err != nil {
			continue
		}
		rec := readGoldenRecording(t, d.Name())
		opts := Options{Mode: Normal, discardRecording: true, sloOptional: true, Switches: withPlannerSwitches(nil)}
		opts.stop = func(r *replayer, ev learnrec.RawEvent) bool {
			if ev.Kind != saturation.KindAnalyze {
				return false
			}
			_, applied, err := r.analyzedOf(ev)
			require.NoError(t, err)
			var fresh saturation.AnalyzeEvent
			require.NoError(t, ev.DecodeData(&fresh))
			in, err := decodeInput(fresh.Input)
			require.NoError(t, err)
			assert.Equal(t, in, applied, "%s seq %d: the replay wrote into its input", d.Name(), ev.Seq)
			compared++
			return false
		}
		_, err := replayFrom(context.Background(), BytesSource(rec), opts)
		require.NoError(t, err, d.Name())
	}
	assert.Positive(t, compared)
}
