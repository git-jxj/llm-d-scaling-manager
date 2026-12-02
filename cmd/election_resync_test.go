package main

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/controller"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/controllerstatus"
)

const electionResyncTestNS = "scaling-manager-election-test"

// A replica bootstraps at start, then waits for the lease while the policy
// changes. Its engines' first cycle must read the policy as it is when the
// lease is won: here a model made passive in between, which the
// scale-from-zero engine would otherwise wake.
func TestElectionResyncReadsWhatChangedWhileStandby(t *testing.T) {
	t.Setenv("POD_NAMESPACE", electionResyncTestNS)
	t.Setenv("LLMSM_PASSIVE", "")
	s := runtime.NewScheme()
	if err := corev1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	policy := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: config.ScalingPolicyConfigMapName(), Namespace: electionResyncTestNS},
		Data:       map[string]string{config.GlobalDefaultsKey: "kvCacheThreshold: 0.8\n"},
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(policy).Build()
	cfg := config.NewTestConfig()
	if cfg.PolicySource() == config.PolicySourceLocal && !cfg.PolicyNamespaceIsSeparate() {
		cfg.SetPolicyNamespace(electionResyncTestNS, config.PolicySourceLocal)
	}
	r := &controller.ConfigMapReconciler{Reader: c, Scheme: s, Config: cfg,
		Recorder: record.NewFakeRecorder(100), Status: controllerstatus.New(c, c, electionResyncTestNS)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := r.BootstrapInitialConfigMaps(ctx); err != nil {
		t.Fatal(err)
	}
	if p, _ := config.ResolvePassive(cfg, "team-a", "m", nil); p {
		t.Fatal("passive before the policy says so")
	}

	// While standby: the model is made passive.
	policy.Data[config.GlobalDefaultsKey] = "kvCacheThreshold: 0.8\npassive: true\n"
	if err := c.Update(ctx, policy); err != nil {
		t.Fatal(err)
	}

	resync := newElectionResync(r.BootstrapInitialConfigMaps)
	seen := make(chan bool, 1)
	runnable := optimizeLoopRunnable(resync.before(func(context.Context) (optimizeLooper, error) {
		p, _ := config.ResolvePassive(cfg, "team-a", "m", nil)
		seen <- p
		return idleLooper{}, nil
	}))
	// The manager starts its leader runnables together, in no set order.
	go func() { _ = runnable(ctx) }()
	go func() {
		if err := resync.Start(ctx); err != nil {
			t.Error(err)
		}
	}()

	select {
	case p := <-seen:
		if !p {
			t.Error("the engine was built on the policy read at process start: the model made passive while standby is not passive")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the engine was never built")
	}
	select {
	case <-resync.Done():
	default:
		t.Error("Done is not closed after the read")
	}
}

// The engine is not built before the read, and a runnable stopped while it
// waits returns nil without building it.
func TestElectionResyncHoldsTheEngineUntilRead(t *testing.T) {
	release := make(chan struct{})
	resync := newElectionResync(func(ctx context.Context) error {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return ctx.Err()
	})
	built := make(chan struct{}, 1)
	runnable := optimizeLoopRunnable(resync.before(func(context.Context) (optimizeLooper, error) {
		built <- struct{}{}
		return idleLooper{}, nil
	}))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runnable(ctx) }()
	startErr := make(chan error, 1)
	go func() { startErr <- resync.Start(ctx) }()

	select {
	case <-built:
		t.Fatal("the engine was built before the ConfigMaps were read")
	case <-time.After(200 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("a runnable stopped while it waited returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the runnable did not return once its context ended")
	}
	select {
	case <-built:
		t.Error("the engine was built after the context ended")
	default:
	}
	if err := <-startErr; err == nil {
		t.Error("a read cut short returned nil")
	}
	select {
	case <-resync.Done():
		t.Error("Done closed without a read")
	default:
	}
	close(release)
}

// A read that fails stops the manager: Start returns the error, and Done
// stays open, so neither the engines nor the scaler's decisions run on a
// policy this replica could not read.
func TestElectionResyncFailedReadStopsTheManager(t *testing.T) {
	want := errors.New("forbidden")
	resync := newElectionResync(func(context.Context) error { return want })
	if err := resync.Start(context.Background()); !errors.Is(err, want) {
		t.Errorf("Start returned %v, want %v", err, want)
	}
	select {
	case <-resync.Done():
		t.Error("Done closed after a failed read")
	default:
	}
}
