package config

import (
	"errors"
	"strings"
	"testing"
)

// The keda setting reads auto or absent, from the settings ConfigMap or
// LLMSM_KEDA; unset is auto.
func TestKEDAMode_Parses(t *testing.T) {
	t.Setenv("PROMETHEUS_BASE_URL", "https://p:9090")
	c, err := LoadWithSettings(nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.KEDAMode() != KEDAModeAuto || c.KEDAForcedAbsent() {
		t.Fatalf("unset: %q, forced %v; want auto", c.KEDAMode(), c.KEDAForcedAbsent())
	}

	t.Setenv(KEDAModeKey, "absent")
	if c, err = LoadWithSettings(nil, "", nil); err != nil {
		t.Fatal(err)
	}
	if !c.KEDAForcedAbsent() {
		t.Fatalf("LLMSM_KEDA=absent: %q, not forced", c.KEDAMode())
	}

	// The setting wins over the environment, as every restart setting does.
	if c, err = LoadWithSettings(nil, "", map[string]string{SettingKEDA: "auto"}); err != nil {
		t.Fatal(err)
	}
	if c.KEDAForcedAbsent() {
		t.Fatal("keda=auto in the settings did not override LLMSM_KEDA=absent")
	}
	t.Setenv(KEDAModeKey, "")
	if c, err = LoadWithSettings(nil, "", map[string]string{SettingKEDA: "absent"}); err != nil {
		t.Fatal(err)
	}
	if !c.KEDAForcedAbsent() {
		t.Fatal("keda=absent in the settings is not forced")
	}
	if k, ok := SettingLoaderKey(SettingKEDA); !ok || k != KEDAModeKey {
		t.Fatalf("keda's loader key %q, %v; want %s", k, ok, KEDAModeKey)
	}
}

// A value that is neither auto nor absent is refused, and the controller does
// not start, from the environment and from the settings ConfigMap alike: a
// rejected keda falling through to auto would take the KEDA path.
func TestKEDAMode_InvalidIsRefused(t *testing.T) {
	t.Setenv("PROMETHEUS_BASE_URL", "https://p:9090")
	for _, bad := range []string{"off", "Absent", "true", "present"} {
		t.Setenv(KEDAModeKey, bad)
		if _, err := LoadWithSettings(nil, "", nil); err == nil || !strings.Contains(err.Error(), KEDAModeKey) {
			t.Errorf("LLMSM_KEDA=%q: err %v; want a refused start naming %s", bad, err, KEDAModeKey)
		}
	}
	t.Setenv(KEDAModeKey, "")

	_, rep := ParseSettings(map[string]string{SettingKEDA: "off"}, "")
	if why, ok := rep.Rejected[SettingKEDA]; !ok || !strings.Contains(why, "auto or absent") {
		t.Fatalf("keda=off in the settings: rejected %v; want keda rejected, naming auto or absent", rep.Rejected)
	}
	for _, bad := range []string{"off", "Absent"} {
		c, err := LoadWithSettings(nil, "", map[string]string{SettingKEDA: bad})
		if err == nil || !strings.Contains(err.Error(), SettingKEDA) {
			t.Errorf("keda=%q in the settings: err %v, mode %q; want a refused start naming %s", bad, err, c.KEDAMode(), SettingKEDA)
		}
	}
}

// ResolveKEDA with keda=absent takes the path without KEDA while the CRD is
// served, and never asks discovery.
func TestResolveKEDA_ForcedWhileServed(t *testing.T) {
	c := &Config{}
	c.infrastructure.kedaMode = KEDAModeAbsent
	asked := 0
	p := c.ResolveKEDA(func() (bool, error) { asked++; return true, nil })
	if !p.Absent || !p.Forced || p.How() != "forced" {
		t.Fatalf("forced while served: %+v (%s); want absent, forced", p, p.How())
	}
	if asked != 0 {
		t.Fatalf("discovery asked %d times; a forced path asks nothing", asked)
	}
	if !c.KEDAAbsent() {
		t.Fatal("KEDAAbsent is false on the forced path: models would not be passive")
	}
	if passive, source := ResolvePassive(c, "ns", "m", nil); !passive || source != PassiveSourceNoKEDA {
		t.Fatalf("a model set active on the forced path: passive %v, source %q; want passive, %s", passive, source, PassiveSourceNoKEDA)
	}
}

// Negative control: auto keeps today's detection. Served is the KEDA path,
// not served is the path without KEDA, and an error keeps the KEDA path.
func TestResolveKEDA_AutoUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name    string
		present bool
		err     error
		absent  bool
		how     string
	}{
		{name: "served", present: true, absent: false, how: "detected"},
		{name: "not served", present: false, absent: true, how: "detected"},
		{name: "cannot tell", present: true, err: errors.New("forbidden"), absent: false, how: "assumed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &Config{}
			asked := 0
			p := c.ResolveKEDA(func() (bool, error) { asked++; return tc.present, tc.err })
			if asked != 1 {
				t.Fatalf("discovery asked %d times; auto asks once", asked)
			}
			if p.Absent != tc.absent || p.Forced || p.How() != tc.how || c.KEDAAbsent() != tc.absent {
				t.Fatalf("%+v (%s), KEDAAbsent %v; want absent %v, %s", p, p.How(), c.KEDAAbsent(), tc.absent, tc.how)
			}
		})
	}
}
