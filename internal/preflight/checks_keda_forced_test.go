package preflight

import (
	"context"
	"strings"
	"testing"
)

// TestKEDACRD_ForcedAbsent: with the keda setting forcing the path without
// KEDA, keda.crd does not depend on the CRD: served or not, it passes while
// every model is passive and fails naming a model set active, and the other
// keda.* checks never apply, so nothing reads a KEDA object. Negative
// control: the CRD served with keda=auto passes on the CRD and runs them.
func TestKEDACRD_ForcedAbsent(t *testing.T) {
	others := []string{"keda.version", "keda.networkpolicy", "keda.mtls"}
	for _, served := range []bool{true, false} {
		for _, refused := range [][]string{nil, {"team-a/acme/chat"}} {
			name := map[bool]string{true: "served", false: "not served"}[served]
			if refused != nil {
				name += ", a model set active"
			}
			t.Run(name, func(t *testing.T) {
				f := newFixture(t)
				if !served {
					f = f.remove("CustomResourceDefinition", "scaledobjects.keda.sh")
				}
				env := f.env(t)
				env.KEDAForcedAbsent = true
				env.NoKEDA = func() (bool, []string) { return true, refused }
				rep := Run(context.Background(), env)
				r := only(t, rep, "keda.crd")
				want, detail := Pass, "not used: the keda setting is absent"
				if refused != nil {
					want, detail = Fail, "team-a/acme/chat"
				}
				if r.Status != want || !strings.Contains(r.Detail, detail) {
					t.Errorf("keda.crd %s %q, want %s containing %q", r.Status, r.Detail, want, detail)
				}
				for _, other := range others {
					if !notApplicable(rep, other) {
						t.Errorf("%s ran with the keda setting absent", other)
					}
				}
			})
		}
	}

	// The preflight Job has no running controller to ask (no NoKEDA, no
	// KEDAForcedAbsent): the settings ConfigMap's keda=absent forces it.
	for _, served := range []bool{true, false} {
		f := newFixture(t)
		if !served {
			f = f.remove("CustomResourceDefinition", "scaledobjects.keda.sh")
		}
		f.settings["keda"] = "absent"
		rep := Run(context.Background(), f.env(t))
		if r := only(t, rep, "keda.crd"); r.Status != Pass || !strings.Contains(r.Detail, "not used: the keda setting is absent") {
			t.Errorf("Job, keda=absent in the settings, served %v: keda.crd %s %q, want PASS not used", served, r.Status, r.Detail)
		}
		for _, other := range others {
			if !notApplicable(rep, other) {
				t.Errorf("Job, keda=absent in the settings: %s ran against KEDA", other)
			}
		}
	}

	f := newFixture(t)
	env := f.env(t)
	env.NoKEDA = func() (bool, []string) { return false, nil }
	rep := Run(context.Background(), env)
	if r := only(t, rep, "keda.crd"); r.Status != Pass || strings.Contains(r.Detail, "not used") {
		t.Errorf("auto, served: keda.crd %s %q, want the CRD's PASS", r.Status, r.Detail)
	}
	if notApplicable(rep, "keda.version") {
		t.Error("auto, served: keda.version skipped")
	}
}
