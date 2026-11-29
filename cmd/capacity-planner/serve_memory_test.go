package main

import (
	"bufio"
	"compress/gzip"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/signals/learnrec"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/whatifapi"
)

// padKind is a kind of an owner no replay drives: a padded recording's extra
// events are skipped by every reader, so its answer is the original's.
const padKind = "padding.Note"

// writePadded writes to path the recording at from, gzipped, with about pad
// bytes of padKind events spread after its lines, renumbered: a large
// recording, a day-long one's size, whose answer is the small one's.
func writePadded(t *testing.T, from, path string, pad int) {
	t.Helper()
	gz, err := os.ReadFile(from)
	require.NoError(t, err)
	raw, err := gunzipped(gz)
	require.NoError(t, err)
	rec, err := learnrec.Read(raw)
	require.NoError(t, err)
	require.NotEmpty(t, rec.Events)
	f, err := os.Create(path)
	require.NoError(t, err)
	defer func() { require.NoError(t, f.Close()) }()
	z, err := gzip.NewWriterLevel(f, gzip.BestSpeed)
	require.NoError(t, err)
	w := bufio.NewWriter(z)
	const chunk = 64 << 10
	data := []byte(`{"Pad":"` + strings.Repeat("x", chunk) + `"}`)
	perEvent := pad / len(rec.Events) / chunk
	seq := uint64(0)
	line := func(now time.Time, kind string, d []byte) {
		seq++
		b, err := learnrec.Line(seq, now, kind, d)
		require.NoError(t, err)
		_, err = w.Write(b)
		require.NoError(t, err)
	}
	for _, ev := range rec.Events {
		line(ev.Now, ev.Kind, ev.Data)
		for range perEvent {
			line(ev.Now, padKind, data)
		}
	}
	require.NoError(t, w.Flush())
	require.NoError(t, z.Close())
	require.Positive(t, perEvent, "a recording of %d events and %d bytes of padding", len(rec.Events), pad)
}

// ownProcessEnv, set to the test's name, says the test binary was started
// to run that test alone (inProcessOfItsOwn).
const ownProcessEnv = "CAPACITY_PLANNER_TEST_OWN_PROCESS"

// inProcessOfItsOwn reports whether t runs in a process of its own. If it
// does not, it runs t's test alone in the test binary started again, logs
// what that printed, fails t if it failed, and reports false: the caller
// returns.
func inProcessOfItsOwn(t *testing.T) bool {
	t.Helper()
	if os.Getenv(ownProcessEnv) == t.Name() {
		return true
	}
	args := []string{"-test.run=^" + regexp.QuoteMeta(t.Name()) + "$", "-test.count=1", "-test.v"}
	if d, ok := t.Deadline(); ok {
		args = append(args, "-test.timeout="+time.Until(d).String())
	}
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), ownProcessEnv+"="+t.Name())
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()) {
		t.Logf("in a process of its own:\n%s", out)
	} else {
		for line := range strings.Lines(string(out)) {
			if strings.Contains(line, " MiB") {
				t.Logf("in a process of its own: %s", strings.TrimSpace(line))
			}
		}
	}
	require.NoError(t, err, "the test failed in a process of its own")
	require.Contains(t, string(out), "--- PASS: "+t.Name(), "the test did not run in a process of its own")
	return false
}

// retainedPeak runs fn and returns the most heap it saw retained above what
// was retained before fn ran. While fn runs, a sampler forces a collection
// and reads the heap that collection found live, again and again: what fn
// holds at that moment. It does not wait for the collector's own pace, which
// a loaded machine slows, so garbage the collector has not reached yet is
// not counted as held.
func retainedPeak(fn func()) uint64 {
	sample := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	read := func() uint64 {
		runtime.GC()
		metrics.Read(sample)
		return sample[0].Value.Uint64()
	}
	before := read()
	var peak atomic.Uint64
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			if v := read(); v > peak.Load() {
				peak.Store(v)
			}
			select {
			case <-done:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	fn()
	close(done)
	<-stopped
	if p := peak.Load(); p > before {
		return p - before
	}
	return 0
}

// A recording is resolved in passes, never held: a recording padded to
// 256 MiB with events no reader uses holds at most 32 MiB more than the
// small recording it pads while it is resolved, and answers as that one
// does. Read whole, as serve did, it held the recording near three times
// over: the bytes, each event's line and data, and the replay's own
// recording. The measure is held to catch that: a resolve beside which a
// part of the recording four times the bound is held measures over the
// bound.
//
// The heap is the process's, so the test measures in a process of its own
// (inProcessOfItsOwn): in the package's, what an earlier test's goroutines
// still hold or allocate is weighed with the resolve. That is the likely
// cause of the 25 to 71 MiB #544 saw, a hypothesis and not a proven one: it
// was not reproduced. On the parent commit, run alone under load, the test
// measured 1 to 2 MiB in 10 of 10 runs.
func TestServeResolvesALargeRecordingWithoutHoldingIt(t *testing.T) {
	if !inProcessOfItsOwn(t) {
		return
	}
	const pad = 256 << 20
	dir := t.TempDir()
	paddedPath := filepath.Join(dir, "padded.jsonl.gz")
	writePadded(t, olsSweep, paddedPath, pad)
	b, err := os.ReadFile(olsSweep)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plain.jsonl.gz"), b, 0o644))
	// Each resolve has a source of its own, so none answers from what an
	// earlier one read.
	resolve := func(name string) *whatifapi.Resolved {
		src := &servedSources{recordings: dir, warn: io.Discard}
		res, err := src.Resolve(context.Background(), whatifapi.InputsRequest{Model: "model-02",
			Source: &whatifapi.SourceRequest{Kind: whatifapi.SourceRecording, Name: name}})
		require.NoError(t, err)
		return res
	}
	// A collection at a tenth of the live heap keeps the process small
	// between the sampler's collections.
	defer debug.SetGCPercent(debug.SetGCPercent(10))
	var plain, padded *whatifapi.Resolved
	small := retainedPeak(func() { plain = resolve("plain.jsonl.gz") })
	held := retainedPeak(func() { padded = resolve("padded.jsonl.gz") })
	bound := small + pad/8
	t.Logf("resolving the recording held %d MiB at most, padded to %d MiB %d MiB, bound %d MiB",
		small>>20, pad>>20, held>>20, bound>>20)
	assert.Less(t, held, bound, "the recording was held: %d MiB of a %d MiB recording, %d MiB unpadded",
		held>>20, pad>>20, small>>20)

	// The measure catches a held recording: the padded recording's first
	// bytes, four times the bound, decompressed and held while it is
	// resolved, as serve held the whole of it when it read it whole. Four
	// times is the least that misses the bound by a clear margin, and it
	// keeps the control's own peak near 140 MiB.
	kept := retainedPeak(func() {
		gz, err := os.Open(paddedPath)
		require.NoError(t, err)
		defer func() { require.NoError(t, gz.Close()) }()
		z, err := gzip.NewReader(gz)
		require.NoError(t, err)
		part := make([]byte, 4*bound)
		_, err = io.ReadFull(z, part)
		require.NoError(t, err)
		resolve("padded.jsonl.gz")
		runtime.KeepAlive(part)
	})
	t.Logf("with %d MiB of the recording held, %d MiB", (4*bound)>>20, kept>>20)
	assert.GreaterOrEqual(t, kept, bound, "a held recording measures under the bound: %d MiB", kept>>20)

	assert.Equal(t, "padded.jsonl.gz", padded.Inputs.Source.Name)
	padded.Inputs.Source.Name = plain.Inputs.Source.Name
	assert.Equal(t, plain.Inputs, padded.Inputs, "the padding changed the inputs")
	assert.Equal(t, plain.Series, padded.Series, "the padding changed the series")
	assert.NotEqual(t, plain.Content, padded.Content, "two recordings of other bytes share an id")
}
