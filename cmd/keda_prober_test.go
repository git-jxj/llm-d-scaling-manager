package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/config"
	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/utils/crd"
)

// With keda=absent on a cluster that serves the KEDA ScaledObject CRD, no
// re-detection runs: the controller is never switched or restarted onto the
// KEDA path, however many probe ticks pass. Negative control: the path
// DETECTED absent gets the probe, and the same served CRD ends it with
// ErrKEDAInstalled, the restart, on the first tick.
func TestKEDAProber_ForcedNeverSwitches(t *testing.T) {
	var asked atomic.Int32
	served := func() (bool, error) { asked.Add(1); return true, nil }

	if unforced := (&config.Config{}).ResolveKEDA(served); unforced.Absent {
		t.Fatal("precondition: an unforced config detected KEDA served and took the KEDA path, as it must")
	}
	cfg := forcedConfig(t)
	asked.Store(0)
	path := cfg.ResolveKEDA(served)
	if !path.Absent || !path.Forced || asked.Load() != 0 {
		t.Fatalf("forced while served: %+v, discovery asked %d times; want absent, forced, never asked", path, asked.Load())
	}
	if p := kedaProber(path, served); p != nil {
		// What would happen if it ran: ticks against a served CRD.
		p.Interval, p.Log = 5*time.Millisecond, logr.Discard()
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		t.Fatalf("a KEDA probe was built on the forced path; its Start returned %v", p.Start(ctx))
	}
	if asked.Load() != 0 {
		t.Fatalf("discovery asked %d times on the forced path", asked.Load())
	}

	// Negative control: detected absent, then served at the first tick.
	served2 := false
	detected := (&config.Config{}).ResolveKEDA(func() (bool, error) { return served2, nil })
	if !detected.Absent || detected.Forced {
		t.Fatalf("precondition: %+v; want detected absent", detected)
	}
	served2 = true
	p := kedaProber(detected, func() (bool, error) { return served2, nil })
	if p == nil {
		t.Fatal("no KEDA probe on the path detected absent: a KEDA installed later would never be taken up")
	}
	p.Interval, p.Log = 5*time.Millisecond, logr.Discard()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Start(ctx); !errors.Is(err, crd.ErrKEDAInstalled) {
		t.Fatalf("detected absent, CRD then served: Start returned %v; want ErrKEDAInstalled", err)
	}

	if kedaProber(config.KEDAPath{}, served) != nil {
		t.Fatal("a KEDA probe on the KEDA path")
	}
}

// forcedConfig loads a config with LLMSM_KEDA=absent.
func forcedConfig(t *testing.T) *config.Config {
	t.Helper()
	t.Setenv("PROMETHEUS_BASE_URL", "https://p:9090")
	t.Setenv(config.KEDAModeKey, string(config.KEDAModeAbsent))
	c, err := config.Load(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	return c
}
