package steadystate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/engines/analyzers/slo"
)

// The slo analyzer's v2 latency windows (slo.SwitchV2WindowEvidence) survive
// a controller restart in one ConfigMap per model in the controller's
// namespace: step 1 of docs/proposals/shared-evidence-per-consumer-estimates.md.
// One model's window, kept as steps, is about 326 KiB in the document of a
// large P/D model at the full window, so the windows do not fit beside the
// learned state in its one ConfigMap (learnedStateMaxBytes); one ConfigMap
// each gives every model the API server's 1 MiB object limit.
//
// The store runs only with LEARNED_STATE_SNAPSHOT on and the switch on in the
// slo analyzer (KeepsModelWindows). With either off it makes no API call, and
// the learned-state document is not touched either way.
//
// It follows the learned-state store's rules. Only the acting (leader)
// controller runs a cycle, so only it restores and writes. It restores once,
// on its first cycle, before the slo analyzer observes; until a list has
// succeeded it writes nothing, so a store it could not read is never
// overwritten from an empty memory. It writes at most once per
// learnedStateInterval, and a model's window only when a step was cut (its
// digest changed) or learnedStateRefresh has passed, each in a
// read-modify-write that retries on a conflict. A window whose document does
// not fit modelWindowMaxBytes is not written at all, never cut to fit: it
// stays in memory and the reason is logged. A ConfigMap whose model the
// analyzer no longer keeps -- the model was deleted, forgotten or evicted, or
// its stored window was not restored -- is deleted. The windows' models live
// in other namespaces than the controller's, and an owner reference cannot
// cross a namespace, so this sweep is the cleanup path.
const (
	// modelWindowPrefix opens each ConfigMap's name; a hash of the model's
	// key (modelWindowName) ends it. The controller's Role
	// (config/base/rbac/model-window-role.yaml) grants create, update and
	// delete on ConfigMaps in the namespace: names made per model cannot be
	// listed in a Role.
	modelWindowPrefix = "scaling-manager-v2-window-"
	// modelWindowComponent is the app.kubernetes.io/component label every
	// window ConfigMap carries, and the store lists by.
	modelWindowComponent = "v2-window"
	// modelWindowVersion is the document's format version, and part of its
	// data key, as for the learned state: a document of another version is
	// left in place on a write, and never restored.
	modelWindowVersion = 1
	// modelWindowMaxBytes bounds a document. modelWindowMaxData bounds all a
	// ConfigMap's data, other versions' documents included, below the API
	// server's 1 MiB object limit with room for its metadata.
	modelWindowMaxBytes = 900 << 10
	modelWindowMaxData  = 960 << 10
	// The annotations that name a ConfigMap's model. A label value cannot
	// hold a model ID (a "/" is not allowed), so the name is a hash and these
	// say whose it is.
	modelWindowNamespaceAnnotation = "llm-d.ai/model-namespace"
	modelWindowModelAnnotation     = "llm-d.ai/model-id"
)

// modelWindowLabels are the labels of every window ConfigMap.
func modelWindowLabels() map[string]string {
	return map[string]string{"app.kubernetes.io/component": modelWindowComponent,
		"app.kubernetes.io/part-of": "scaling-manager"}
}

// modelWindowKey is the ConfigMap data key this version's document lives
// under.
func modelWindowKey() string { return fmt.Sprintf("v%d", modelWindowVersion) }

// modelWindowName is the ConfigMap name of the model keyed key
// (namespace|model, the slo analyzer's key): the same key always gives the
// same name, and the name is a valid object name whatever the model ID holds.
func modelWindowName(key string) string {
	sum := sha256.Sum256([]byte(key))
	return modelWindowPrefix + hex.EncodeToString(sum[:])[:20]
}

// modelWindowDoc is one model's stored document.
type modelWindowDoc struct {
	Version   int                `json:"version"`
	WrittenAt time.Time          `json:"writtenAt"`
	Writer    learnedStateWriter `json:"writer"`
	// Model is the window's key, namespace|model: the restore checks it
	// against the ConfigMap's name, so a document copied under another
	// model's name is not taken for that model's.
	Model  string                  `json:"model"`
	Window slo.ModelWindowSnapshot `json:"window"`
}

// rejected says why a document will not be restored from the ConfigMap
// named name, or "".
func (d modelWindowDoc) rejected(name string) string {
	switch {
	case d.Version != modelWindowVersion:
		return fmt.Sprintf("version %d, this controller reads %d", d.Version, modelWindowVersion)
	case d.Writer.Identity == "" || d.Writer.Namespace == "":
		return "the document names no writer"
	case d.Writer.Namespace != config.SystemNamespace():
		return "written by a controller in another namespace"
	case d.Model == "" || modelWindowName(d.Model) != name:
		return "the document names another model than the ConfigMap"
	}
	return ""
}

// modelWindowKeeper is the part of the slo analyzer that exports and
// restores its v2 windows, taken as an optional interface as
// modelInputsObserver is.
type modelWindowKeeper interface {
	KeepsModelWindows() bool
	ExportModelWindows() map[string]slo.ModelWindowSnapshot
	RestoreModelWindows(map[string]slo.ModelWindowSnapshot) slo.ModelWindowsRestore
}

var _ modelWindowKeeper = (*slo.Analyzer)(nil)

// modelWindowStoreState is the engine's between-cycle state for the store.
type modelWindowStoreState struct {
	// restored is set once a list has succeeded. Until then nothing is
	// written or deleted.
	restored bool
	lastTry  time.Time
	lastPass time.Time
	// written is, per model key, what was last written and when.
	written map[string]modelWindowWritten
	// lastErr is the last failure reported per operation and model, so each
	// is logged once per change (reportModelWindowErr).
	lastErr map[string]string
}

type modelWindowWritten struct {
	digest string
	at     time.Time
}

// modelWindows is the slo analyzer as the keeper of its v2 windows, nil
// where it is not one or the store is off: LEARNED_STATE_SNAPSHOT off, or
// slo.SwitchV2WindowEvidence off.
func (e *Engine) modelWindows() modelWindowKeeper {
	if e.Config == nil || !e.Config.LearnedStateSnapshotEnabled() {
		return nil
	}
	k, _ := e.sloAnalyzer.(modelWindowKeeper)
	if k == nil || !k.KeepsModelWindows() {
		return nil
	}
	return k
}

// reportModelWindowErr logs a failure of op on what (a model key, or "" for
// the list) at Error once per change of its error, and its recovery once.
func (e *Engine) reportModelWindowErr(logger logr.Logger, op, what string, err error, msg string, kv ...any) {
	st := &e.modelWindowStore
	if st.lastErr == nil {
		st.lastErr = map[string]string{}
	}
	slot := op + "|" + what
	text := ""
	if err != nil {
		text = err.Error()
	}
	prev := st.lastErr[slot]
	if text == prev {
		return
	}
	if text == "" {
		delete(st.lastErr, slot)
	} else {
		st.lastErr[slot] = text
	}
	kv = append(kv, "namespace", config.SystemNamespace(), "operation", op)
	if what != "" {
		kv = append(kv, "model", what)
	}
	if err != nil {
		logger.Error(err, msg, kv...)
		return
	}
	if prev != "" {
		logger.Info("Model windows: the store works again", kv...)
	}
}

// listModelWindows is every window ConfigMap in the controller's namespace,
// by name.
func (e *Engine) listModelWindows(ctx context.Context) (map[string]*corev1.ConfigMap, error) {
	var list corev1.ConfigMapList
	if err := e.learnedStateReader().List(ctx, &list, client.InNamespace(config.SystemNamespace()),
		client.MatchingLabels(modelWindowLabels())); err != nil {
		return nil, err
	}
	out := make(map[string]*corev1.ConfigMap, len(list.Items))
	for i := range list.Items {
		out[list.Items[i].Name] = &list.Items[i]
	}
	return out, nil
}

// restoreModelWindows runs at the start of a cycle until a list has
// succeeded, and hands the slo analyzer every stored window that is of this
// version, names its own model and was written in this namespace. The
// analyzer then leaves out a window last used too long ago. Each window left
// out is logged with its reason, and the model starts with an empty window.
func (e *Engine) restoreModelWindows(ctx context.Context, now time.Time) {
	k := e.modelWindows()
	if k == nil {
		return
	}
	st := &e.modelWindowStore
	if st.restored || (!st.lastTry.IsZero() && now.Sub(st.lastTry) < learnedStateInterval) {
		return
	}
	st.lastTry = now
	logger := ctrl.LoggerFrom(ctx).WithName("model-windows")
	cms, err := e.listModelWindows(ctx)
	if err != nil {
		e.reportModelWindowErr(logger, "read", "", err,
			"Model windows: could not list the stored windows; nothing restored, and nothing will be written until a list succeeds")
		return
	}
	e.reportModelWindowErr(logger, "read", "", nil, "")
	st.restored = true
	snap := map[string]slo.ModelWindowSnapshot{}
	rejected := 0
	for _, name := range slices.Sorted(maps.Keys(cms)) {
		doc, why := decodeModelWindow(cms[name])
		if why != "" {
			rejected++
			logger.Info("Model windows: a stored window is not restored; its model starts with an empty window",
				"configMap", name, "reason", why)
			continue
		}
		snap[doc.Model] = doc.Window
	}
	rep := k.RestoreModelWindows(snap)
	for _, key := range slices.Sorted(maps.Keys(rep.Reasons)) {
		logger.Info("Model windows: a stored window is not restored; its model starts with an empty window",
			"configMap", modelWindowName(key), "model", key, "reason", rep.Reasons[key])
	}
	logger.Info("Model windows: stored windows restored", "stored", len(cms), "restored", rep.Restored,
		"rejected", rejected, "aged", rep.Aged, "unreadable", rep.Unreadable, "present", rep.Present,
		"overLimit", rep.OverLimit)
}

// decodeModelWindow is the document of this version in cm, or why it is
// not restored.
func decodeModelWindow(cm *corev1.ConfigMap) (modelWindowDoc, string) {
	raw, ok := cm.Data[modelWindowKey()]
	if !ok {
		return modelWindowDoc{}, fmt.Sprintf("no document of version %d", modelWindowVersion)
	}
	var doc modelWindowDoc
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return modelWindowDoc{}, "the document does not decode: " + err.Error()
	}
	if why := doc.rejected(cm.Name); why != "" {
		return modelWindowDoc{}, why
	}
	return doc, ""
}

// modelWindowDigest identifies a window by what changes when a step is cut:
// its last cycles change every cycle, and are written with the step, with
// the refresh, or not at all (a restart loses at most ModelStep of them).
func modelWindowDigest(w slo.ModelWindowSnapshot) string {
	return strings.Join([]string{w.Prefill, w.Decode, w.PrefillArgs, w.DecodeArgs,
		w.Through.UTC().Format(time.RFC3339Nano), fmt.Sprint(w.Steps)}, "|")
}

// encodeModelWindow is the document of the window w of the model key, or an
// error when it does not fit budget. Never cut to fit: a window with part of
// its steps refits to another fit than the controller's.
func encodeModelWindow(key string, w slo.ModelWindowSnapshot, now time.Time, budget int) (string, error) {
	raw, err := json.Marshal(modelWindowDoc{Version: modelWindowVersion, WrittenAt: now,
		Writer: learnedStateWriter{Namespace: config.SystemNamespace(), Identity: learnedStateIdentity()},
		Model:  key, Window: w})
	if err != nil {
		return "", err
	}
	if len(raw) > budget {
		return "", fmt.Errorf("the window's document is %d bytes, over its bound of %d; kept in memory only, and not written", len(raw), budget)
	}
	return string(raw), nil
}

// writeModelWindows writes each model's window whose steps changed, or whose
// last write is learnedStateRefresh old, at most once per
// learnedStateInterval, and deletes the ConfigMaps of models whose windows
// the analyzer no longer keeps.
func (e *Engine) writeModelWindows(ctx context.Context, now time.Time) {
	k := e.modelWindows()
	if k == nil {
		return
	}
	st := &e.modelWindowStore
	if !st.restored || (!st.lastPass.IsZero() && now.Sub(st.lastPass) < learnedStateInterval) {
		return
	}
	st.lastPass = now
	logger := ctrl.LoggerFrom(ctx).WithName("model-windows")
	cms, err := e.listModelWindows(ctx)
	if err != nil {
		e.reportModelWindowErr(logger, "read", "", err, "Model windows: could not list the stored windows; none written or deleted")
		return
	}
	e.reportModelWindowErr(logger, "read", "", nil, "")
	if st.written == nil {
		st.written = map[string]modelWindowWritten{}
	}
	windows := k.ExportModelWindows()
	kept := make(map[string]bool, len(windows))
	for _, key := range slices.Sorted(maps.Keys(windows)) {
		name := modelWindowName(key)
		kept[name] = true
		w := windows[key]
		digest := modelWindowDigest(w)
		if last, ok := st.written[key]; ok && last.digest == digest && now.Sub(last.at) < learnedStateRefresh {
			continue
		}
		if err := e.writeModelWindow(ctx, key, w, now); err != nil {
			e.reportModelWindowErr(logger, "write", key, err, "Model windows: the window was not written", "configMap", name)
			continue
		}
		e.reportModelWindowErr(logger, "write", key, nil, "", "configMap", name)
		st.written[key] = modelWindowWritten{digest: digest, at: now}
	}
	for key := range st.written {
		if _, ok := windows[key]; !ok {
			delete(st.written, key)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cms)) {
		if kept[name] {
			continue
		}
		cm := cms[name]
		err := e.client.Delete(ctx, cm, client.Preconditions{UID: &cm.UID, ResourceVersion: &cm.ResourceVersion})
		switch {
		case err == nil:
			logger.Info("Model windows: the stored window of a model whose window is no longer kept was deleted",
				"configMap", name, "model", cm.Annotations[modelWindowNamespaceAnnotation]+"|"+cm.Annotations[modelWindowModelAnnotation])
			e.reportModelWindowErr(logger, "delete", name, nil, "")
		case apierrors.IsNotFound(err), apierrors.IsConflict(err):
			// Gone already, or written since it was listed: the next pass
			// judges it again.
		default:
			e.reportModelWindowErr(logger, "delete", name, err, "Model windows: could not delete a stored window no longer kept")
		}
	}
}

// writeModelWindow writes one model's window in a read-modify-write, retried
// on a conflict or a create that lost a race. Other versions' documents in
// the ConfigMap are kept, and count against modelWindowMaxData.
func (e *Engine) writeModelWindow(ctx context.Context, key string, w slo.ModelWindowSnapshot, now time.Time) error {
	ns, model, _ := strings.Cut(key, "|")
	name := modelWindowName(key)
	return retry.OnError(retry.DefaultRetry, func(err error) bool {
		return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
	}, func() error {
		var cm corev1.ConfigMap
		err := e.learnedStateReader().Get(ctx, client.ObjectKey{Namespace: config.SystemNamespace(), Name: name}, &cm)
		found := err == nil
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		others := 0
		for dk, v := range cm.Data {
			if dk != modelWindowKey() {
				others += len(dk) + len(v)
			}
		}
		raw, err := encodeModelWindow(key, w, now, max(min(modelWindowMaxBytes, modelWindowMaxData-others-len(modelWindowKey())), 0))
		if err != nil {
			return err
		}
		if !found {
			cm = corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: config.SystemNamespace(),
				Labels:      modelWindowLabels(),
				Annotations: map[string]string{modelWindowNamespaceAnnotation: ns, modelWindowModelAnnotation: model}},
				Data: map[string]string{modelWindowKey(): raw}}
			return e.client.Create(ctx, &cm)
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[modelWindowKey()] = raw
		return e.client.Update(ctx, &cm)
	})
}
