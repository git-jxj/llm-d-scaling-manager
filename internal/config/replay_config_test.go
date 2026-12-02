package config

import (
	"testing"
	"time"
)

// The replayed controller (NewReplayConfig) runs with the switches a
// controller installed with no settings starts with: a default that moves in
// the loader and not in NewTestConfig would replay a controller nobody ships.
func TestNewReplayConfig_HasTheLoadersDefaults(t *testing.T) {
	t.Setenv("PROMETHEUS_BASE_URL", "https://prometheus:9090")
	shipped, err := Load(nil, "")
	if err != nil {
		t.Fatalf("Load() failed: %v", err)
	}
	replay := NewReplayConfig(30 * time.Second)
	if got := replay.OptimizationInterval(); got != 30*time.Second {
		t.Errorf("OptimizationInterval = %s, want the recorded 30s", got)
	}
	bools := map[string]func(*Config) bool{
		"ScaleToZeroEnabled":          (*Config).ScaleToZeroEnabled,
		"StickyScaleDownEnabled":      (*Config).StickyScaleDownEnabled,
		"PoolSelectedSupplyEnabled":   (*Config).PoolSelectedSupplyEnabled,
		"LimitedModeEnabled":          (*Config).LimitedModeEnabled,
		"ThroughputAnalyzerEnabled":   (*Config).ThroughputAnalyzerEnabled,
		"LearnedStateSnapshotEnabled": (*Config).LearnedStateSnapshotEnabled,
		"PassiveDefault":              (*Config).PassiveDefault,
	}
	for name, get := range bools {
		if get(replay) != get(shipped) {
			t.Errorf("%s: replay %v, shipped default %v", name, get(replay), get(shipped))
		}
	}
	if replay.ScaleFromZeroMaxConcurrency() != shipped.ScaleFromZeroMaxConcurrency() {
		t.Errorf("ScaleFromZeroMaxConcurrency: replay %d, shipped default %d",
			replay.ScaleFromZeroMaxConcurrency(), shipped.ScaleFromZeroMaxConcurrency())
	}
}
