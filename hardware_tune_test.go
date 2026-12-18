package main

import (
	"os"
	"runtime"
	"testing"

	"hackme/internal/gpuhost"
)

func TestClockTargetOK(t *testing.T) {
	if err := clockTargetOK(1800, 2100); err != nil {
		t.Fatal(err)
	}
	if err := clockTargetOK(2200, 2100); err == nil {
		t.Fatal("expected max rejection")
	}
	if err := clockTargetOK(50, 2100); err == nil {
		t.Fatal("expected floor rejection")
	}
}

func TestParseDPMClockTable(t *testing.T) {
	cur, max := parseDPMClockTable("0: 300Mhz\n1: 1200Mhz *\n2: 1500Mhz\n")
	if cur != 1200 || max != 1500 {
		t.Fatalf("cur=%v max=%v", cur, max)
	}
}

func TestAMDHighestDPMLevel(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/pp_dpm_sclk"
	if err := os.WriteFile(path, []byte("0: 500Mhz\n1: 1200Mhz *\n2: 2100Mhz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	idx, err := amdHighestDPMLevel(path)
	if err != nil || idx != 2 {
		t.Fatalf("idx=%d err=%v", idx, err)
	}
}

func TestBuildHardwareTuneDevicesNotNull(t *testing.T) {
	a := &app{}
	resp := a.buildHardwareTuneResponse()
	if resp.Devices == nil {
		t.Fatal("devices must be non-nil slice for JSON []")
	}
}

func TestBuildHardwareTuneAMDTelemetryLive(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux only")
	}
	if len(gpuhost.ListAMDGPUTelemetry()) == 0 {
		t.Skip("no amdgpu on host")
	}
	a := &app{}
	resp := a.buildHardwareTuneResponse()
	if !resp.AMDTelemetry {
		t.Fatal("expected amd_telemetry true")
	}
	if len(resp.Devices) != 1 {
		t.Fatalf("devices=%d want 1", len(resp.Devices))
	}
	if resp.CanSetPowerLimit {
		t.Fatal("AMD host should not allow PL via API")
	}
	if resp.PresetsAvailable {
		t.Fatal("AMD should not expose NVIDIA preset buttons")
	}
	if resp.Devices[0].Hints.Family == "Unknown" {
		t.Fatalf("hints family=%q for %q", resp.Devices[0].Hints.Family, resp.Devices[0].Name)
	}
}

func TestWorkerGOMAXPROCSForCPUCap(t *testing.T) {
	for _, tc := range []struct {
		v    string
		zero bool
	}{{"", true}, {"abc", true}, {"0", true}, {"100", true}, {"150", true}, {"50", false}, {"1", false}} {
		t.Setenv("HACKME_MINER_CPU_PCT", tc.v)
		n := workerGOMAXPROCSForCPUCap()
		if tc.zero != (n == 0) || n < 0 || n > runtime.NumCPU() {
			t.Fatalf("pct %q → %d", tc.v, n)
		}
	}
}
