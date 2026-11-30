package e2e

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/controllerstatus"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/registry"
	"github.com/llm-d-incubation/llm-d-scaling-manager/test/utils"
)

// Passive mode on a cluster with no KEDA (docs/proposals/passive-without-keda.md,
// issue #487). Run by make test-e2e-no-keda on a cluster the infra was
// deployed on with SCALER_BACKEND=none; every spec fails, never skips, when
// KEDA is there, since a run on the wrong cluster proves nothing.
//
// The model's own per-model entry says passive: false and wants one more
// replica, so the controller would scale it if it could: the spec shows the
// workload registered from its label, the would-be count published, active
// refused, and spec.replicas held for a window three HPA syncs long. Then the
// label goes, and the controller forgets the workload.
var _ = Describe("Passive mode without KEDA", Serial, Label("no-keda"), Ordered, func() {
	m := newPassiveModel("nokeda")
	var (
		pc    *utils.PrometheusClient
		since time.Time
	)

	// sel selects the model's series: the variant is named after its
	// Deployment, there being no ScaledObject.
	sel := func() string {
		return fmt.Sprintf(`exported_namespace=%q,variant_name=%q`, cfg.LLMDNamespace, m.deployment())
	}

	BeforeAll(func() {
		since = time.Now()
		Expect(cfg.UseSimulator).To(BeTrue(), "needs the simulator's --fake-metrics: set USE_SIMULATOR=true")
		By("Checking the cluster serves no KEDA: this suite proves nothing on one that does")
		_, err := k8sClient.Discovery().ServerResourcesForGroupVersion("keda.sh/v1alpha1")
		Expect(errors.IsNotFound(err)).To(BeTrue(),
			"keda.sh/v1alpha1 must not be served (got %v): deploy the infra with SCALER_BACKEND=none on a cluster without KEDA", err)

		pc = passiveProm()
		snapshotPolicy()
		DeferCleanup(m.remove)

		By("Writing the model's entry: thresholds that want one more replica, and passive: false")
		m.policy(wouldScaleUp, ptr.To(false))

		By("Standing the model up at 1 replica, then labelling its Deployment for registration")
		m.create(1, false)
		labelDeployment(m.deployment(), map[string]string{registry.ObserveLabel: "true"}, map[string]string{
			registry.ModelIDAnnotation:     m.modelID(),
			registry.MinReplicasAnnotation: "1",
			registry.MaxReplicasAnnotation: "4",
		})
	})

	It("says in the controller status that KEDA is absent", func() {
		Eventually(func(g Gomega) {
			cm, err := k8sClient.CoreV1().ConfigMaps(cfg.LLMSMNamespace).Get(ctx, controllerstatus.ConfigMapName, metav1.GetOptions{})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(cm.Data[controllerstatus.KeyKEDAAbsent]).To(ContainSubstring("every model is passive"))
			GinkgoWriter.Printf("NO-KEDA-EVIDENCE %s: %s\n", controllerstatus.KeyKEDAAbsent, cm.Data[controllerstatus.KeyKEDAAbsent])
		}, 2*time.Minute, 5*time.Second).Should(Succeed())
	})

	It("registers the labelled workload and refuses active", func() {
		expectLog(since, 3*time.Minute, "Passive mode entered", m.modelID(), `"mode": "hold"`, `"source": "noKEDA"`)
		expectLog(since, time.Minute, "Active refused", m.modelID())
	})

	It("publishes the would-be count in hold, and scales nothing", func() {
		Eventually(func(g Gomega) {
			desired := promValue(pc, "max(llmsm_desired_replicas{"+sel()+"})")
			on := promValue(pc, "max(llmsm_passive_mode{"+sel()+`,mode="hold"})`)
			g.Expect(on).To(Equal(1.0), "llmsm_passive_mode{mode=hold} is %v", on)
			g.Expect(wouldScaleUp.wants(desired, 1)).To(BeTrue(),
				"llmsm_desired_replicas=%v: the controller does not yet want to scale up from 1", desired)
			GinkgoWriter.Printf("NO-KEDA-EVIDENCE desired=%v passive_mode{hold}=%v at %s\n", desired, on, time.Now().UTC().Format(time.RFC3339))
		}, 4*time.Minute, 5*time.Second).Should(Succeed())

		rec := recordReplicas(m.deployment())
		time.Sleep(passiveHoldWindow)
		samples := rec.Stop("no-keda-hold")
		expectSpecHeld("no-keda-hold", samples, 1)
		desired := promValue(pc, "max(llmsm_desired_replicas{"+sel()+"})")
		Expect(wouldScaleUp.wants(desired, 1)).To(BeTrue(),
			"after the window llmsm_desired_replicas=%v: a window in which the controller wanted nothing proves nothing", desired)
	})

	It("forgets the workload once its label is removed", func() {
		labelDeployment(m.deployment(), map[string]string{registry.ObserveLabel: ""}, nil)
		Eventually(func(g Gomega) {
			on := promValue(pc, "max(llmsm_passive_mode{"+sel()+"})")
			g.Expect(on).To(Equal(-1.0), "llmsm_passive_mode for %s is still %v", m.deployment(), on)
		}, 3*time.Minute, 5*time.Second).Should(Succeed())
	})
})

// labelDeployment merges labels and annotations into the model namespace's
// Deployment name; an empty label value removes the label.
func labelDeployment(name string, labels, annotations map[string]string) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		dep, err := k8sClient.AppsV1().Deployments(cfg.LLMDNamespace).Get(ctx, name, metav1.GetOptions{})
		g.Expect(err).NotTo(HaveOccurred())
		if dep.Labels == nil {
			dep.Labels = map[string]string{}
		}
		for k, v := range labels {
			if v == "" {
				delete(dep.Labels, k)
			} else {
				dep.Labels[k] = v
			}
		}
		if len(annotations) > 0 && dep.Annotations == nil {
			dep.Annotations = map[string]string{}
		}
		for k, v := range annotations {
			dep.Annotations[k] = v
		}
		_, err = k8sClient.AppsV1().Deployments(cfg.LLMDNamespace).Update(context.Background(), dep, metav1.UpdateOptions{})
		g.Expect(err).NotTo(HaveOccurred())
	}, 30*time.Second, time.Second).Should(Succeed())
	GinkgoWriter.Printf("NO-KEDA-EVIDENCE %s labels %v annotations %v at %s\n",
		types.NamespacedName{Namespace: cfg.LLMDNamespace, Name: name}, labels, annotations, time.Now().UTC().Format(time.RFC3339))
}
