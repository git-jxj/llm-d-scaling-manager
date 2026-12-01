package config

import "fmt"

// KEDAMode is the keda setting (LLMSM_KEDA): how the controller chooses
// between the KEDA path and passive mode without KEDA
// (docs/proposals/passive-without-keda.md).
type KEDAMode string

const (
	// KEDAModeAuto, the default, asks the API server's discovery whether the
	// KEDA ScaledObject CRD is served, once at start (crd.DetectKEDA).
	KEDAModeAuto KEDAMode = "auto"
	// KEDAModeAbsent takes the path without KEDA whether or not the CRD is
	// served: every model is passive, the labelled workloads are registered,
	// and nothing reads or writes a ScaledObject or a TriggerAuthentication.
	// For passive mode on a cluster whose KEDA serves another autoscaler.
	KEDAModeAbsent KEDAMode = "absent"
)

// KEDAModeKey is the loader key (environment variable and config.yaml name)
// of the keda setting.
const KEDAModeKey = "LLMSM_KEDA"

// ParseKEDAMode reads a keda value: auto or absent. An empty value is auto.
func ParseKEDAMode(v string) (KEDAMode, error) {
	switch KEDAMode(v) {
	case "", KEDAModeAuto:
		return KEDAModeAuto, nil
	case KEDAModeAbsent:
		return KEDAModeAbsent, nil
	}
	return "", fmt.Errorf("%q is not %s or %s", v, KEDAModeAuto, KEDAModeAbsent)
}

// KEDAMode returns the keda setting in force: the settings ConfigMap's keda
// key, else LLMSM_KEDA, else auto. Read once at start. Thread-safe.
func (c *Config) KEDAMode() KEDAMode {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.infrastructure.kedaMode == "" {
		return KEDAModeAuto
	}
	return c.infrastructure.kedaMode
}

// KEDAForcedAbsent reports whether the keda setting forces the path without
// KEDA (KEDAModeAbsent). Thread-safe.
func (c *Config) KEDAForcedAbsent() bool {
	return c.KEDAMode() == KEDAModeAbsent
}

// KEDAPath is the path ResolveKEDA chose at start.
type KEDAPath struct {
	// Absent is the path without KEDA: every model passive, the labelled
	// workloads registered.
	Absent bool
	// Forced says the keda setting chose it (KEDAModeAbsent), and discovery
	// was not asked.
	Forced bool
	// DetectErr is the error discovery answered with. The KEDA path is kept
	// then: a Forbidden or a timeout never turns a scaling cluster passive.
	DetectErr error
}

// How says how the path was chosen: "forced" by the keda setting,
// "detected" by discovery, or "assumed" when discovery could not tell.
func (p KEDAPath) How() string {
	switch {
	case p.Forced:
		return "forced"
	case p.DetectErr != nil:
		return "assumed"
	}
	return "detected"
}

// ResolveKEDA chooses the KEDA path once, at start, and records it
// (SetKEDAAbsent). With the keda setting absent the path without KEDA is
// taken and detect is never called. With auto, detect reports whether the
// KEDA ScaledObject CRD is served (crd.DetectKEDA): absent only on a proof,
// and an error keeps the KEDA path.
func (c *Config) ResolveKEDA(detect func() (present bool, err error)) KEDAPath {
	var p KEDAPath
	switch {
	case c.KEDAForcedAbsent():
		p = KEDAPath{Absent: true, Forced: true}
	default:
		present, err := detect()
		p = KEDAPath{Absent: err == nil && !present, DetectErr: err}
	}
	c.SetKEDAAbsent(p.Absent)
	return p
}
