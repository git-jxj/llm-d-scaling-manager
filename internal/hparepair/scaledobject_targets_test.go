package hparepair

import (
	"context"
	"testing"
	"time"

	kedav1alpha1 "github.com/kedacore/keda/v2/apis/keda/v1alpha1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// ScaledObjectTargets names the workloads KEDA's HPAs scale, by the HPA's
// owner, and reads no ScaledObject: an HPA no ScaledObject owns is left out,
// and the namespace and kind are part of the key.
func TestScaledObjectTargets(t *testing.T) {
	so := scaledObject("llama", "u1")
	kedaHPA := hpaFor(so, t0)
	plain := &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{Name: "plain", Namespace: modelNS},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{MaxReplicas: 2,
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{APIVersion: "apps/v1", Kind: "Deployment", Name: "other"}},
	}
	other := hpaFor(scaledObject("glm", "u2"), t0.Add(time.Minute))
	other.Namespace = "elsewhere"
	other.Spec.ScaleTargetRef.Kind = "LeaderWorkerSet"
	var soReads int
	c := fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(so, kedaHPA, plain, other).
		WithInterceptorFuncs(interceptor.Funcs{Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*kedav1alpha1.ScaledObject); ok {
				soReads++
			}
			return cl.Get(ctx, key, obj, opts...)
		}, List: func(ctx context.Context, cl client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*kedav1alpha1.ScaledObjectList); ok {
				soReads++
			}
			return cl.List(ctx, list, opts...)
		}}).Build()

	got, err := ScaledObjectTargets(context.Background(), c, modelNS)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[modelNS+"/Deployment/llama"] != "llama" {
		t.Fatalf("in %s: %v; want only %s/Deployment/llama to ScaledObject llama", modelNS, got, modelNS)
	}
	all, err := ScaledObjectTargets(context.Background(), c, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all["elsewhere/LeaderWorkerSet/glm"] != "glm" {
		t.Fatalf("every namespace: %v; want llama and elsewhere/LeaderWorkerSet/glm", all)
	}
	if soReads != 0 {
		t.Fatalf("read ScaledObjects %d times; it must read HPAs only", soReads)
	}
}

// A failed HPA list is returned, never read as "no ScaledObject".
func TestScaledObjectTargets_ListError(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(newScheme(t)).
		WithInterceptorFuncs(interceptor.Funcs{List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return apierrors.NewForbidden(schema.GroupResource{Group: "autoscaling", Resource: "horizontalpodautoscalers"}, "", nil)
		}}).Build()
	if got, err := ScaledObjectTargets(context.Background(), c, modelNS); err == nil {
		t.Fatalf("a forbidden list answered %v and no error", got)
	}
}
