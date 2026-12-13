//go:build opencl

package gpupoh

import (
	"strings"
	"testing"
)

func TestOCLLabelReportsEffectiveLaunch(t *testing.T) {
	t.Setenv("HACKME_OPENCL_NPT", "24")
	t.Setenv("HACKME_OPENCL_LOCAL", "0")
	acc := &oclAccel{devID: 3, tuning: oclTuningFor("AMD", "Radeon RX 580")}
	if label := acc.Label(); !strings.Contains(label, "launch_npt=24 launch_local=64") {
		t.Fatalf("label must report the safety-adjusted shape: %q", label)
	}
}

func TestOCLPolarisOverridesKeepSafePair(t *testing.T) {
	for _, tc := range []struct {
		npt, local         string
		wantNPT, wantLocal int
	}{
		{"", "0", 32, 64},
		{"24", "0", 24, 64},
		{"24", "", 24, 64},
		{"bad", "0", 32, 64},
		{"1025", "0", 32, 64},
		{"999999999999999999999999999", "0", 32, 64},
		{"2", "0", 2, 0},
		{"1", "0", 1, 0},
		{"32", "96", 32, 96},
		{"0", "-1", 32, 64},
		{"-1", "1025", 32, 64},
		{"1024", "1024", 1024, 1024},
	} {
		t.Run(tc.npt+"/"+tc.local, func(t *testing.T) {
			t.Setenv("HACKME_OPENCL_NPT", tc.npt)
			t.Setenv("HACKME_OPENCL_LOCAL", tc.local)
			cfg := oclTuningFor("AMD", "Radeon RX 580")
			if cfg.noncesPerThread != tc.wantNPT || cfg.localSize != tc.wantLocal {
				t.Fatalf("got %+v, want NPT=%d LOCAL=%d", cfg, tc.wantNPT, tc.wantLocal)
			}
		})
	}
}

func TestOCLNonPolarisOverridesUnchanged(t *testing.T) {
	t.Setenv("HACKME_OPENCL_NPT", "24")
	t.Setenv("HACKME_OPENCL_LOCAL", "0")
	for _, device := range []struct{ vendor, name string }{
		{"NVIDIA", "GeForce RTX 5060 Ti"},
		{"AMD", "Radeon RX 7900 XTX"},
	} {
		cfg := oclTuningFor(device.vendor, device.name)
		if cfg.noncesPerThread != 24 || cfg.localSize != 0 {
			t.Fatalf("non-Polaris override changed: %+v", cfg)
		}
	}
}
