package steadystate

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
)

// windowSpy is the slo analyzer with its v2 windows' switch, export and
// restore replaced: it keeps windows when keeps is set, exports out and
// records what it is handed.
type windowSpy struct {
	*slo.Analyzer
	keeps bool
	out   map[string]slo.ModelWindowSnapshot
	in    map[string]slo.ModelWindowSnapshot
}

func (s *windowSpy) KeepsModelWindows() bool { return s.keeps }

func (s *windowSpy) ExportModelWindows() map[string]slo.ModelWindowSnapshot { return s.out }

func (s *windowSpy) RestoreModelWindows(w map[string]slo.ModelWindowSnapshot) slo.ModelWindowsRestore {
	s.in = w
	return slo.ModelWindowsRestore{Restored: len(w)}
}

func v2Windows(t0 time.Time) map[string]slo.ModelWindowSnapshot {
	return map[string]slo.ModelWindowSnapshot{
		"ns|a":       {Prefill: "p", Decode: "d", Seen: t0, Through: t0.Add(-5 * time.Minute), Steps: 3, Evidence: strings.Repeat("A", 4000)},
		"ns|org/b-1": {Prefill: "p", Decode: "d", Seen: t0.Add(-time.Hour), Steps: 1, Evidence: strings.Repeat("B", 4000)},
	}
}

// windowEngine is an engine with the snapshot on and spy as its slo
// analyzer.
func windowEngine(t *testing.T, c client.Client, spy *windowSpy) *Engine {
	t.Helper()
	e := snapshotEngine(t, c, &stateSpy{})
	e.sloAnalyzer = spy
	return e
}

func windowConfigMaps(t *testing.T, c client.Client) map[string]corev1.ConfigMap {
	t.Helper()
	var list corev1.ConfigMapList
	require.NoError(t, c.List(context.Background(), &list, client.InNamespace(config.SystemNamespace()),
		client.MatchingLabels(modelWindowLabels())))
	out := map[string]corev1.ConfigMap{}
	for _, cm := range list.Items {
		out[cm.Name] = cm
	}
	return out
}

// callCounter counts every call a client makes, by verb.
type callCounter map[string]int

func (n callCounter) funcs() interceptor.Funcs {
	return interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			n["get"]++
			return c.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			n["list"]++
			return c.List(ctx, list, opts...)
		},
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			n["create"]++
			return c.Create(ctx, obj, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			n["update"]++
			return c.Update(ctx, obj, opts...)
		},
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			n["delete"]++
			return c.Delete(ctx, obj, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			n["patch"]++
			return c.Patch(ctx, obj, patch, opts...)
		},
	}
}

// logLines captures every log line's message and fields.
func logLines(lines *[]map[string]any) context.Context {
	return logr.NewContext(context.Background(), funcr.NewJSON(func(obj string) {
		var line map[string]any
		if json.Unmarshal([]byte(obj), &line) == nil {
			*lines = append(*lines, line)
		}
	}, funcr.Options{}))
}

func TestModelWindowStore_NamesAreDeterministicObjectNames(t *testing.T) {
	a, b := modelWindowName("ns|org/Model_7B:v1"), modelWindowName("ns|org/Model_7B:v1")
	assert.Equal(t, a, b, "the same model, the same name")
	assert.NotEqual(t, a, modelWindowName("ns2|org/Model_7B:v1"), "another namespace, another name")
	assert.Regexp(t, `^scaling-manager-v2-window-[0-9a-f]{20}$`, a, "a valid ConfigMap name whatever the model ID holds")
}

// The document reads back as written; and its model is held to the name it
// is stored under.
func TestModelWindowStore_EncodeDecodeRoundTrip(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	w := v2Windows(t0)["ns|a"]
	raw, err := encodeModelWindow("ns|a", w, t0, modelWindowMaxBytes)
	require.NoError(t, err)
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: modelWindowName("ns|a")}, Data: map[string]string{modelWindowKey(): raw}}
	doc, why := decodeModelWindow(cm)
	require.Empty(t, why)
	assert.Equal(t, "ns|a", doc.Model)
	assert.Equal(t, modelWindowVersion, doc.Version)
	assert.Equal(t, w, doc.Window)

	cm.Name = modelWindowName("ns|other")
	_, why = decodeModelWindow(cm)
	assert.Equal(t, "the document names another model than the ConfigMap", why)
}

// A restart and a leader hand-off: one controller writes each model's window
// in its own ConfigMap, and the next controller's slo analyzer is handed them
// all.
func TestModelWindowStore_SurvivesARestart(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	old := windowEngine(t, c, &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: v2Windows(t0)})
	old.restoreModelWindows(context.Background(), t0)
	old.writeModelWindows(context.Background(), t0)
	cms := windowConfigMaps(t, c)
	require.Len(t, cms, 2, "one ConfigMap per model")
	cm := cms[modelWindowName("ns|org/b-1")]
	assert.Equal(t, "ns", cm.Annotations[modelWindowNamespaceAnnotation])
	assert.Equal(t, "org/b-1", cm.Annotations[modelWindowModelAnnotation])
	assert.Equal(t, modelWindowLabels(), cm.Labels)

	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true}
	next := windowEngine(t, c, spy)
	next.restoreModelWindows(context.Background(), t0.Add(time.Minute))
	assert.Equal(t, v2Windows(t0), spy.in, "the next controller's slo analyzer is handed them")

	_, lsCM := storedDocOrNil(t, c)
	assert.Nil(t, lsCM, "the learned-state ConfigMap is not touched")
}

func storedDocOrNil(t *testing.T, c client.Client) (string, *corev1.ConfigMap) {
	t.Helper()
	var cm corev1.ConfigMap
	err := c.Get(context.Background(), client.ObjectKey{Namespace: config.SystemNamespace(), Name: learnedStateConfigMap}, &cm)
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	require.NoError(t, err)
	return cm.Data[learnedStateKey()], &cm
}

// With the switch off -- the constructor's setting -- or the snapshot off,
// the store makes no API call at all, over many cycles.
func TestModelWindowStore_OffMakesNoAPICall(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct{ keeps, snapshot bool }{
		"switch off":   {keeps: false, snapshot: true},
		"snapshot off": {keeps: true, snapshot: false},
	} {
		t.Run(name, func(t *testing.T) {
			calls := callCounter{}
			c := fake.NewClientBuilder().WithInterceptorFuncs(calls.funcs()).Build()
			e := windowEngine(t, c, &windowSpy{Analyzer: slo.New(nil, nil), keeps: tc.keeps, out: v2Windows(t0)})
			config.SetLearnedStateSnapshotForTest(e.Config, tc.snapshot)
			for i := range 30 {
				now := t0.Add(time.Duration(i) * time.Minute)
				e.restoreModelWindows(context.Background(), now)
				e.writeModelWindows(context.Background(), now)
			}
			assert.Empty(t, calls, "no API call")
		})
	}
	// The real analyzer, from its constructor, keeps no window.
	assert.False(t, slo.New(nil, nil).KeepsModelWindows(), "off from the constructor")
	calls := callCounter{}
	c := fake.NewClientBuilder().WithInterceptorFuncs(calls.funcs()).Build()
	e := snapshotEngine(t, c, &stateSpy{})
	e.sloAnalyzer = slo.New(nil, nil)
	e.restoreModelWindows(context.Background(), t0)
	e.writeModelWindows(context.Background(), t0)
	assert.Empty(t, calls, "no API call from the constructor's analyzer")
}

// stored puts a window document in the store as raw, under the model key's
// name.
func stored(t *testing.T, c client.Client, name string, doc modelWindowDoc) {
	t.Helper()
	raw, err := json.Marshal(doc)
	require.NoError(t, err)
	require.NoError(t, c.Create(context.Background(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: config.SystemNamespace(), Labels: modelWindowLabels()},
		Data:       map[string]string{modelWindowKey(): string(raw)},
	}))
}

// A stored window of another version, of another model than its name says,
// or written in another namespace is not restored: the model starts with an
// empty window, the reason is logged, and the next write pass deletes it.
func TestModelWindowStore_RestoreRejectsAMismatch(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	w := v2Windows(t0)["ns|a"]
	writer := learnedStateWriter{Namespace: config.SystemNamespace(), Identity: "old"}
	stored(t, c, modelWindowName("ns|good"), modelWindowDoc{Version: modelWindowVersion, Writer: writer, Model: "ns|good", Window: w})
	stored(t, c, modelWindowName("ns|v2"), modelWindowDoc{Version: modelWindowVersion + 1, Writer: writer, Model: "ns|v2", Window: w})
	stored(t, c, modelWindowName("ns|moved"), modelWindowDoc{Version: modelWindowVersion, Writer: writer, Model: "ns|other", Window: w})
	stored(t, c, modelWindowName("ns|far"), modelWindowDoc{Version: modelWindowVersion,
		Writer: learnedStateWriter{Namespace: "elsewhere", Identity: "old"}, Model: "ns|far", Window: w})

	var lines []map[string]any
	ctx := logLines(&lines)
	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true}
	e := windowEngine(t, c, spy)
	e.restoreModelWindows(ctx, t0)
	assert.Equal(t, map[string]slo.ModelWindowSnapshot{"ns|good": w}, spy.in, "only the matching window is handed over")
	reasons := map[string]string{}
	for _, l := range lines {
		if r, ok := l["reason"].(string); ok {
			reasons[l["configMap"].(string)] = r
		}
	}
	assert.Equal(t, map[string]string{
		modelWindowName("ns|v2"):    "version 2, this controller reads 1",
		modelWindowName("ns|moved"): "the document names another model than the ConfigMap",
		modelWindowName("ns|far"):   "written by a controller in another namespace",
	}, reasons)

	spy.out = map[string]slo.ModelWindowSnapshot{"ns|good": w}
	e.writeModelWindows(ctx, t0)
	cms := windowConfigMaps(t, c)
	assert.Len(t, cms, 1, "the rejected windows are deleted")
	assert.Contains(t, cms, modelWindowName("ns|good"))
}

// A stored window last used longer ago than the window ages out in the slo
// analyzer itself: the learned state's rule, it ages on last use.
func TestModelWindowStore_RestoreRejectsAnAgedWindow(t *testing.T) {
	t0 := time.Now().UTC()
	c := fake.NewClientBuilder().Build()
	writer := learnedStateWriter{Namespace: config.SystemNamespace(), Identity: "old"}
	stored(t, c, modelWindowName("ns|old"), modelWindowDoc{Version: modelWindowVersion, Writer: writer, Model: "ns|old",
		Window: slo.ModelWindowSnapshot{Prefill: "p", Decode: "d", Seen: t0.Add(-slo.ModelWindow - time.Minute), Evidence: "x"}})
	a := slo.New(nil, nil)
	require.NoError(t, a.SetSwitchesForReplay(map[string]bool{slo.SwitchV2WindowEvidence: true}))
	var lines []map[string]any
	e := snapshotEngine(t, c, &stateSpy{})
	e.sloAnalyzer = a
	e.restoreModelWindows(logLines(&lines), t0)
	assert.Empty(t, a.ExportModelWindows(), "nothing restored")
	found := false
	for _, l := range lines {
		if l["reason"] == slo.ModelWindowAged && l["model"] == "ns|old" {
			found = true
		}
	}
	assert.True(t, found, "the age is logged as the reason: %v", lines)
}

// A window whose document is over its bound is not written, nor cut to fit:
// it stays in memory, the reason is logged, and the other models' windows
// are written.
func TestModelWindowStore_AWindowOverItsBoundIsNotWritten(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	windows := v2Windows(t0)
	windows["ns|big"] = slo.ModelWindowSnapshot{Prefill: "p", Decode: "d", Seen: t0, Steps: 150,
		Evidence: strings.Repeat("Z", modelWindowMaxBytes)}
	var lines []map[string]any
	ctx := logLines(&lines)
	e := windowEngine(t, c, &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: windows})
	e.restoreModelWindows(ctx, t0)
	e.writeModelWindows(ctx, t0)
	cms := windowConfigMaps(t, c)
	assert.Len(t, cms, 2)
	assert.NotContains(t, cms, modelWindowName("ns|big"), "not written, not truncated")
	assert.Len(t, windows["ns|big"].Evidence, modelWindowMaxBytes, "kept in memory as it was")
	logged := false
	for _, l := range lines {
		if l["model"] == "ns|big" && strings.Contains(l["error"].(string), "over its bound") {
			logged = true
		}
	}
	assert.True(t, logged, "the reason is logged")
	_, err := encodeModelWindow("ns|big", windows["ns|big"], t0, modelWindowMaxBytes)
	assert.ErrorContains(t, err, "kept in memory only")
}

// Writes are paced: at most one pass per learnedStateInterval, and a window
// is written again only when a step was cut, or at the refresh.
func TestModelWindowStore_WritesAreRateLimited(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	calls := callCounter{}
	c := fake.NewClientBuilder().WithInterceptorFuncs(calls.funcs()).Build()
	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: v2Windows(t0)}
	e := windowEngine(t, c, spy)
	writes := func() int { return calls["create"] + calls["update"] }
	e.restoreModelWindows(context.Background(), t0)
	e.writeModelWindows(context.Background(), t0)
	require.Equal(t, 2, writes())

	a := spy.out["ns|a"]
	a.Steps, a.Through = 4, t0
	spy.out["ns|a"] = a
	e.writeModelWindows(context.Background(), t0.Add(30*time.Second))
	assert.Equal(t, 2, writes(), "within the interval, nothing")
	e.writeModelWindows(context.Background(), t0.Add(time.Minute))
	assert.Equal(t, 3, writes(), "past it, only the window whose steps changed")
	e.writeModelWindows(context.Background(), t0.Add(5*time.Minute))
	assert.Equal(t, 3, writes(), "nothing changed, nothing written")
	e.writeModelWindows(context.Background(), t0.Add(learnedStateRefresh+time.Minute))
	assert.Equal(t, 5, writes(), "the refresh writes both")
}

// An update that loses to another writer is retried on a fresh read, and
// lands.
func TestModelWindowStore_AConflictIsRetried(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	updates, conflicts := 0, 1
	c := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			updates++
			if conflicts > 0 {
				conflicts--
				return apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, obj.GetName(), errors.New("moved"))
			}
			return c.Update(ctx, obj, opts...)
		},
	}).Build()
	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: map[string]slo.ModelWindowSnapshot{"ns|a": v2Windows(t0)["ns|a"]}}
	e := windowEngine(t, c, spy)
	e.restoreModelWindows(context.Background(), t0)
	e.writeModelWindows(context.Background(), t0)
	a := spy.out["ns|a"]
	a.Steps = 9
	spy.out["ns|a"] = a
	e.writeModelWindows(context.Background(), t0.Add(time.Minute))
	assert.Equal(t, 2, updates, "one conflict, one retry")
	cm := windowConfigMaps(t, c)[modelWindowName("ns|a")]
	doc, why := decodeModelWindow(&cm)
	require.Empty(t, why)
	assert.Equal(t, 9, doc.Window.Steps, "the retry landed")
}

// A model whose window the analyzer no longer keeps -- the model deleted,
// forgotten or evicted -- loses its ConfigMap on the next pass.
func TestModelWindowStore_ADroppedModelIsCleanedUp(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	spy := &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: v2Windows(t0)}
	e := windowEngine(t, c, spy)
	e.restoreModelWindows(context.Background(), t0)
	e.writeModelWindows(context.Background(), t0)
	require.Len(t, windowConfigMaps(t, c), 2)
	delete(spy.out, "ns|org/b-1")
	e.writeModelWindows(context.Background(), t0.Add(time.Minute))
	cms := windowConfigMaps(t, c)
	assert.Len(t, cms, 1)
	assert.Contains(t, cms, modelWindowName("ns|a"))
}

// A list that fails restores nothing and writes nothing, until a restore's
// list works: an empty memory never replaces, nor deletes, a store it could
// not read, even when the write pass's own list works.
func TestModelWindowStore_AFailedListWritesNothing(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	fail := true
	calls := callCounter{}
	inner := calls.funcs()
	c := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if fail {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "", errors.New("no"))
			}
			return c.List(ctx, list, opts...)
		},
		Create: inner.Create, Update: inner.Update, Delete: inner.Delete,
	}).Build()
	writer := learnedStateWriter{Namespace: config.SystemNamespace(), Identity: "old"}
	stored(t, c, modelWindowName("ns|kept"), modelWindowDoc{Version: modelWindowVersion, Writer: writer, Model: "ns|kept",
		Window: v2Windows(t0)["ns|a"]})
	clear(calls)
	e := windowEngine(t, c, &windowSpy{Analyzer: slo.New(nil, nil), keeps: true, out: v2Windows(t0)})
	e.restoreModelWindows(context.Background(), t0)
	fail = false
	e.writeModelWindows(context.Background(), t0)
	fail = true
	e.restoreModelWindows(context.Background(), t0.Add(2*time.Minute))
	fail = false
	e.writeModelWindows(context.Background(), t0.Add(2*time.Minute))
	assert.Empty(t, calls, "nothing written or deleted while the restore cannot list the store")
	assert.Contains(t, windowConfigMaps(t, c), modelWindowName("ns|kept"))
	e.restoreModelWindows(context.Background(), t0.Add(4*time.Minute))
	e.writeModelWindows(context.Background(), t0.Add(4*time.Minute))
	assert.Equal(t, 2, calls["create"])
}

// Another version's document in a ConfigMap is kept beside this one's, as
// the learned-state store keeps it.
func TestModelWindowStore_KeepsAnotherVersionsDocument(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().Build()
	name := modelWindowName("ns|a")
	require.NoError(t, c.Create(context.Background(), &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: config.SystemNamespace(), Labels: modelWindowLabels()},
		Data:       map[string]string{"v9": "future"},
	}))
	e := windowEngine(t, c, &windowSpy{Analyzer: slo.New(nil, nil), keeps: true,
		out: map[string]slo.ModelWindowSnapshot{"ns|a": v2Windows(t0)["ns|a"]}})
	e.restoreModelWindows(context.Background(), t0)
	e.writeModelWindows(context.Background(), t0)
	cm := windowConfigMaps(t, c)[name]
	assert.Equal(t, "future", cm.Data["v9"])
	assert.Contains(t, cm.Data, modelWindowKey())
}
