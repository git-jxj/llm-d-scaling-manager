package e2e

import (
	"fmt"
	"slices"
	"time"

	kedav1alpha1 "github.com/kedacore/keda/v2/apis/keda/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/constants"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/controllerstatus"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/registry"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils/crd"
	"github.com/llm-d-incubation/llm-d-scaling-manager/test/e2e/fixtures"
	"github.com/llm-d-incubation/llm-d-scaling-manager/test/utils"
)

// Passive mode without KEDA, forced, on a cluster that serves KEDA: the
// controller runs with LLMSM_KEDA=absent (docs/proposals/passive-without-keda.md).
// Run with the passive specs (label passive), whose cluster has KEDA; it fails,
// never skips, when KEDA is not served, since a run there proves nothing the
// no-keda specs do not.
//
// Two models. The first is only labelled: it is registered from its label,
// passive, with active refused. The second is labelled AND has a ScaledObject
// with this scaler's trigger beside a foreign one: two owners of its
// replicas, so it is refused with a SecondReplicaOwner event, and KEDA's calls
// about its ScaledObject are refused too. The foreign trigger is what makes
// KEDA build the HPA the refusal is found through: KEDA 2.21 builds none for a
// ScaledObject whose every scaler refuses its metric spec ("no metric specs
// returned from scalers"). The controller never restarts itself onto the KEDA
// path: its container's restart count does not move.
var _ = Describe("Passive mode with keda=absent on a cluster with KEDA", Serial, Label("passive", "keda-forced-absent"), Ordered, func() {
	solo := newPassiveModel("kfa-solo")
	owned := newPassiveModel("kfa-owned")
	var (
		pc       *utils.PrometheusClient
		since    time.Time
		restarts map[string]int32
	)
	// foreign counts pods no one creates: KEDA wires its metric into the HPA,
	// and it asks for no more than minReplicaCount.
	foreign := kedav1alpha1.ScaleTriggers{
		Type:     "kubernetes-workload",
		Name:     "none",
		Metadata: map[string]string{"podSelector": "scaling-manager-e2e/kfa-none=true", "value": "1"},
	}
	sel := func(m passiveModel) string {
		return fmt.Sprintf(`exported_namespace=%q,variant_name=%q`, cfg.LLMDNamespace, m.deployment())
	}

	BeforeAll(func() {
		Expect(cfg.UseSimulator).To(BeTrue(), "needs the simulator's --fake-metrics: set USE_SIMULATOR=true")
		By("Checking the cluster serves KEDA: this spec proves nothing on one that does not")
		_, err := k8sClient.Discovery().ServerResourcesForGroupVersion("keda.sh/v1alpha1")
		Expect(err).NotTo(HaveOccurred(), "keda.sh/v1alpha1 must be served: deploy the infra with SCALER_BACKEND=keda")

		pc = passiveProm()
		snapshotPolicy()
		DeferCleanup(solo.remove)
		DeferCleanup(owned.remove)

		By("Restarting the controller with " + config.KEDAModeKey + "=absent")
		since = time.Now()
		setControllerEnv(config.KEDAModeKey, string(config.KEDAModeAbsent))
		restarts = controllerRestarts()
		GinkgoWriter.Printf("KEDA-FORCED-EVIDENCE controller restarts after the rollout: %v\n", restarts)

		By("Standing up a model that is only labelled, set active and wanting one more replica")
		solo.policy(wouldScaleUp, ptr.To(false))
		solo.create(1, false)
		labelDeployment(solo.deployment(), map[string]string{registry.ObserveLabel: "true"}, map[string]string{
			registry.ModelIDAnnotation: solo.modelID(), registry.MinReplicasAnnotation: "1", registry.MaxReplicasAnnotation: "4"})

		By("Standing up a labelled model that a ScaledObject also scales")
		owned.policy(wouldScaleUp, ptr.To(true))
		owned.create(1, false)
		owned.register(1, 4, fixtures.WithForeignTrigger(foreign))
		Eventually(func(g Gomega) {
			hpas, err := k8sClient.AutoscalingV2().HorizontalPodAutoscalers(cfg.LLMDNamespace).List(ctx, metav1.ListOptions{})
			g.Expect(err).NotTo(HaveOccurred())
			found := slices.ContainsFunc(hpas.Items, func(h autoscalingv2.HorizontalPodAutoscaler) bool {
				return h.Spec.ScaleTargetRef.Name == owned.deployment() && slices.ContainsFunc(h.OwnerReferences,
					func(o metav1.OwnerReference) bool { return o.Kind == "ScaledObject" && o.Name == owned.scaledObject() })
			})
			g.Expect(found).To(BeTrue(), "KEDA has built no HPA for ScaledObject %s yet", owned.scaledObject())
		}, 2*time.Minute, 5*time.Second).Should(Succeed())
		// Labelled only once its HPA is there, so no pass registers it in
		// between: refused from the start, not registered and forgotten.
		labelDeployment(owned.deployment(), map[string]string{registry.ObserveLabel: "true"}, map[string]string{
			registry.ModelIDAnnotation: owned.modelID()})
	})

	It("logs the forced path once and says so in the controller status", func() {
		expectLog(since, 2*time.Minute, "KEDA path: absent, forced by the keda setting", `"how": "forced"`)
		Eventually(func(g Gomega) {
			cm, err := k8sClient.CoreV1().ConfigMaps(cfg.LLMSMNamespace).Get(ctx, controllerstatus.ConfigMapName, metav1.GetOptions{})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(cm.Data[controllerstatus.KeyKEDAAbsent]).To(ContainSubstring("the keda setting is absent"))
			GinkgoWriter.Printf("KEDA-FORCED-EVIDENCE %s: %s\n", controllerstatus.KeyKEDAAbsent, cm.Data[controllerstatus.KeyKEDAAbsent])
		}, 2*time.Minute, 5*time.Second).Should(Succeed())
	})

	It("registers the labelled workload passive, and refuses active", func() {
		expectLog(since, 3*time.Minute, "Passive mode entered", solo.modelID(), `"mode": "hold"`, `"source": "noKEDA"`)
		expectLog(since, time.Minute, "Active refused", solo.modelID())
		Eventually(func(g Gomega) {
			on := promValue(pc, "max(llmsm_passive_mode{"+sel(solo)+`,mode="hold"})`)
			g.Expect(on).To(Equal(1.0), "llmsm_passive_mode{mode=hold} for %s is %v", solo.deployment(), on)
		}, 4*time.Minute, 5*time.Second).Should(Succeed())
		Expect(solo.specReplicas()).To(Equal(int32(1)), "the controller moved a workload it only observes")
	})

	It("refuses the workload a ScaledObject also scales, with a log line and an event", func() {
		expectLog(since, 3*time.Minute, "is not registered", owned.deployment(), owned.scaledObject(), "two owners")
		Eventually(func(g Gomega) {
			evs, err := k8sClient.CoreV1().Events(cfg.LLMDNamespace).List(ctx, metav1.ListOptions{
				FieldSelector: "involvedObject.name=" + owned.deployment()})
			g.Expect(err).NotTo(HaveOccurred())
			i := slices.IndexFunc(evs.Items, func(e corev1.Event) bool {
				return e.Reason == constants.K8SEventSecondReplicaOwner && e.Type == corev1.EventTypeWarning
			})
			g.Expect(i).To(BeNumerically(">=", 0), "no %s event on %s", constants.K8SEventSecondReplicaOwner, owned.deployment())
			GinkgoWriter.Printf("KEDA-FORCED-EVIDENCE event %s: %s\n", evs.Items[i].Reason, evs.Items[i].Message)
		}, 2*time.Minute, 5*time.Second).Should(Succeed())
		Expect(promValue(pc, "max(llmsm_passive_mode{"+sel(owned)+"})")).To(Equal(-1.0),
			"the refused workload %s has passive-mode series", owned.deployment())
	})

	It("refuses KEDA's calls, and stays on the forced path", func() {
		expectLog(since, 3*time.Minute, "KEDA called the external scaler, and the call is refused", owned.scaledObject())
		so := promValue(pc, "max(llmsm_passive_mode{"+fmt.Sprintf(`exported_namespace=%q,variant_name=%q`,
			cfg.LLMDNamespace, owned.scaledObject())+"})")
		Expect(so).To(Equal(-1.0), "ScaledObject %s was registered from a KEDA call", owned.scaledObject())
		_, logs, err := utils.ControllerLogsContain(ctx, k8sClient, cfg.LLMSMNamespace, utils.ControllerDeploymentName,
			"KEDA is installed now", int64(time.Since(since).Seconds())+1)
		Expect(err).NotTo(HaveOccurred())
		Expect(logs).NotTo(ContainSubstring("KEDA is installed now"), "the KEDA probe ran with keda=absent")
		// A probe that fired would end the process, and the new container's
		// log would not hold the line above: the restart count does. Held
		// past a probe interval after the rollout, so a probe had its tick.
		hold := crd.DefaultKEDAProbeInterval + 30*time.Second - time.Since(since)
		if hold < 10*time.Second {
			hold = 10 * time.Second
		}
		Consistently(controllerRestarts, hold, 5*time.Second).Should(Equal(restarts),
			"a controller container restarted with keda=absent while KEDA is served")
	})
})

// controllerRestarts is each controller pod's manager container restart
// count, by pod name.
func controllerRestarts() map[string]int32 {
	GinkgoHelper()
	pods, err := utils.ControllerPods(ctx, k8sClient, cfg.LLMSMNamespace, utils.ControllerDeploymentName)
	Expect(err).NotTo(HaveOccurred())
	Expect(pods).NotTo(BeEmpty(), "no controller pod")
	out := map[string]int32{}
	for _, p := range pods {
		for _, cs := range p.Status.ContainerStatuses {
			if cs.Name == utils.ControllerContainerName {
				out[p.Name] = cs.RestartCount
			}
		}
	}
	Expect(out).To(HaveLen(len(pods)), "a controller pod has no %s container status", utils.ControllerContainerName)
	return out
}

// setControllerEnv sets environment variable name on the controller
// container, waits for the rollout, and restores the variable as it was on
// cleanup.
func setControllerEnv(name, value string) {
	GinkgoHelper()
	// What it was, read before the change, and the restore registered before
	// the rollout wait: a rollout that times out still restores it, and no
	// later spec runs with it.
	d, err := k8sClient.AppsV1().Deployments(cfg.LLMSMNamespace).Get(ctx, utils.ControllerDeploymentName, metav1.GetOptions{})
	Expect(err).NotTo(HaveOccurred())
	var before *corev1.EnvVar
	for _, c := range d.Spec.Template.Spec.Containers {
		if c.Name != utils.ControllerContainerName {
			continue
		}
		if i := slices.IndexFunc(c.Env, func(e corev1.EnvVar) bool { return e.Name == name }); i >= 0 {
			before = c.Env[i].DeepCopy()
		}
	}
	DeferCleanup(func() {
		updateControllerContainer(func(c *corev1.Container) {
			c.Env = slices.DeleteFunc(c.Env, func(e corev1.EnvVar) bool { return e.Name == name })
			if before != nil {
				c.Env = append(c.Env, *before)
			}
		})
	})
	updateControllerContainer(func(c *corev1.Container) {
		c.Env = slices.DeleteFunc(c.Env, func(e corev1.EnvVar) bool { return e.Name == name })
		c.Env = append(c.Env, corev1.EnvVar{Name: name, Value: value})
	})
	GinkgoWriter.Printf("KEDA-FORCED-EVIDENCE controller env %s=%s at %s\n", name, value, time.Now().UTC().Format(time.RFC3339))
}
