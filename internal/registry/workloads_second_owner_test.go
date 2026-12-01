package registry

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
)

// With keda=absent on a cluster that serves KEDA, a labelled workload that a
// ScaledObject also scales has two owners of its replicas: it is refused, with
// a Warning event and a log line once, and a workload registered before the
// ScaledObject appeared is forgotten. One the ScaledObject no longer scales is
// registered again.
func TestWorkloadSource_RefusesAWorkloadAScaledObjectScales(t *testing.T) {
	r := &workloadReader{objs: map[string][]metav1.PartialObjectMetadata{
		"DeploymentList": {
			workload("lab", "llama-decode", observed, map[string]string{ModelIDAnnotation: "meta/llama"}),
			workload("lab", "qwen-decode", observed, map[string]string{ModelIDAnnotation: "qwen/qwen"}),
		},
	}}
	owners := map[string]string{}
	var asked []string
	rec := record.NewFakeRecorder(10)
	reg := New(0)
	s := &WorkloadSource{Reader: r, Registry: reg, Namespaces: []string{"lab"}, Recorder: rec,
		ScaledObjectTargets: func(_ context.Context, ns string) (map[string]string, error) {
			asked = append(asked, ns)
			return owners, nil
		}}

	s.Pass(context.Background())
	if _, ok := reg.Get("lab", "llama-decode"); !ok {
		t.Fatal("llama-decode is not registered while no ScaledObject scales it")
	}

	owners["lab/Deployment/llama-decode"] = "llama-so"
	for range 2 {
		s.Pass(context.Background())
	}
	if _, ok := reg.Get("lab", "llama-decode"); ok {
		t.Fatal("llama-decode is still registered while ScaledObject llama-so scales it")
	}
	if _, ok := reg.Get("lab", "qwen-decode"); !ok {
		t.Fatal("qwen-decode, which no ScaledObject scales, is not registered")
	}
	if len(rec.Events) != 1 {
		t.Fatalf("%d events after two passes, want one (once per change)", len(rec.Events))
	}
	ev := <-rec.Events
	for _, want := range []string{"Warning", constants.K8SEventSecondReplicaOwner, "llama-so", "two owners"} {
		if !strings.Contains(ev, want) {
			t.Errorf("event %q does not say %q", ev, want)
		}
	}
	if len(asked) != 3 || asked[0] != "lab" {
		t.Errorf("asked for the ScaledObject targets of %v; want lab, once per pass", asked)
	}

	delete(owners, "lab/Deployment/llama-decode")
	s.Pass(context.Background())
	if _, ok := reg.Get("lab", "llama-decode"); !ok {
		t.Fatal("llama-decode is not registered again once the ScaledObject no longer scales it")
	}
}

// The key is namespace/Kind/name, from the workload, also on a cluster-wide
// pass: the Deployment a ScaledObject scales is refused, and a
// LeaderWorkerSet of the same name, or a Deployment of that name in another
// namespace, is not.
func TestWorkloadSource_SecondOwnerMatchesNamespaceAndKind(t *testing.T) {
	r := &workloadReader{objs: map[string][]metav1.PartialObjectMetadata{
		"LeaderWorkerSetList": {workload("lab", "glm", observed, map[string]string{ModelIDAnnotation: "z/glm"})},
		"DeploymentList": {
			workload("other", "glm", observed, map[string]string{ModelIDAnnotation: "z/glm"}),
			workload("prod", "glm", observed, map[string]string{ModelIDAnnotation: "z/glm"}),
		},
	}}
	reg := New(0)
	s := &WorkloadSource{Reader: r, Registry: reg, AllNamespaces: true, LeaderWorkerSets: true,
		ScaledObjectTargets: func(context.Context, string) (map[string]string, error) {
			return map[string]string{"lab/Deployment/glm": "so", "prod/Deployment/glm": "so"}, nil
		}}
	s.Pass(context.Background())
	if _, ok := reg.Get("prod", "glm"); ok {
		t.Error("the Deployment prod/glm, which a ScaledObject scales, is registered on a cluster-wide pass")
	}
	if _, ok := reg.Get("lab", "glm"); !ok {
		t.Error("the LeaderWorkerSet lab/glm is refused for a Deployment's ScaledObject")
	}
	if _, ok := reg.Get("other", "glm"); !ok {
		t.Error("the Deployment other/glm is refused for a ScaledObject in lab")
	}
}

// A check that cannot be made (Forbidden on the HPA list) is not read as "no
// ScaledObject": the namespace's pass is a failed list. Nothing new is
// registered, so a workload a ScaledObject scales is never taken in while the
// controller cannot see that ScaledObject; what was registered before is
// kept, as on a failed list; and once the list works the pass registers again.
func TestWorkloadSource_SecondOwnerCheckFailureIsNotAbsence(t *testing.T) {
	r := &workloadReader{objs: map[string][]metav1.PartialObjectMetadata{
		"DeploymentList": {workload("lab", "llama-decode", observed, map[string]string{ModelIDAnnotation: "meta/llama"})},
	}}
	var checkErr error = apierrors.NewForbidden(schema.GroupResource{Group: "autoscaling", Resource: "horizontalpodautoscalers"}, "", nil)
	now := time.Unix(1_000_000, 0)
	reg := New(0)
	s := &WorkloadSource{Reader: r, Registry: reg, Namespaces: []string{"lab"},
		ScaledObjectTargets: func(context.Context, string) (map[string]string, error) {
			return nil, checkErr
		}}
	s.now = func() time.Time { return now }

	s.Pass(context.Background())
	if _, ok := reg.Get("lab", "llama-decode"); ok {
		t.Fatal("a Forbidden HPA list registered the workload: cannot tell was read as no ScaledObject")
	}

	checkErr = nil
	s.Pass(context.Background())
	if _, ok := reg.Get("lab", "llama-decode"); !ok {
		t.Fatal("llama-decode is not registered once the HPAs can be listed and no ScaledObject scales it")
	}

	// Registered before, then the check fails: kept, and a workload labelled
	// meanwhile is not taken in.
	r.objs["DeploymentList"] = append(r.objs["DeploymentList"],
		workload("lab", "qwen-decode", observed, map[string]string{ModelIDAnnotation: "qwen/qwen"}))
	checkErr = errors.New("context deadline exceeded")
	now = now.Add(time.Minute)
	s.Pass(context.Background())
	if _, ok := reg.Get("lab", "llama-decode"); !ok {
		t.Fatal("a failed HPA list dropped llama-decode, registered before: want it kept as on a failed list")
	}
	if _, ok := reg.Get("lab", "qwen-decode"); ok {
		t.Fatal("qwen-decode, labelled while the HPAs could not be listed, was registered without the check")
	}

	checkErr = nil
	s.Pass(context.Background())
	if _, ok := reg.Get("lab", "qwen-decode"); !ok {
		t.Fatal("qwen-decode is not registered once the HPAs can be listed again")
	}
}
