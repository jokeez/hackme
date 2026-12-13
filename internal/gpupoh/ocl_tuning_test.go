//go:build opencl

package gpupoh

import "testing"

func TestOCLPolarisLaunchMatchesTheMeasuredChipOnly(t *testing.T) {
	if !oclPolarisLaunch("AMD", "AMD Radeon RX 580 2048SP (radeonsi, polaris10, ACO)") {
		t.Fatal("rx 580 polaris")
	}
	if !oclPolarisLaunch("Advanced Micro Devices, Inc.", "Ellesmere") {
		t.Fatal("ellesmere")
	}
	if !oclPolarisLaunch("AMD", "gfx803") {
		t.Fatal("gfx803")
	}
	if oclPolarisLaunch("AMD", "AMD Radeon RX 5800 XT") {
		t.Fatal("rx 5800 must not take the polaris launch")
	}
	if oclPolarisLaunch("AMD", "AMD Radeon RX 7900 XTX") {
		t.Fatal("rdna")
	}
	if oclPolarisLaunch("NVIDIA Corporation", "NVIDIA GeForce RTX 5060 Ti") {
		t.Fatal("nvidia")
	}
	if oclPolarisLaunch("Intel(R) Corporation", "Intel(R) Arc(TM) A770") {
		t.Fatal("intel")
	}
}

func TestOCLTuningForKeepsNVIDIAAndObeysEnv(t *testing.T) {
	t.Setenv("HACKME_OPENCL_NPT", "")
	t.Setenv("HACKME_OPENCL_LOCAL", "")
	polaris := oclTuningFor("AMD", "AMD Radeon RX 580 (polaris10)")
	if polaris.noncesPerThread != oclPolarisBlake3NoncesPerThread || polaris.localSize != oclPolarisLocalSize {
		t.Fatalf("polaris %+v", polaris)
	}
	nvidia := oclTuningFor("NVIDIA Corporation", "NVIDIA GeForce RTX 5060 Ti")
	if nvidia.noncesPerThread != oclBlake3NoncesPerThreadDefault || nvidia.localSize != oclLocalSizeDefault {
		t.Fatalf("nvidia %+v", nvidia)
	}
	rdna := oclTuningFor("AMD", "AMD Radeon RX 7900 XTX")
	if rdna.noncesPerThread != oclBlake3NoncesPerThreadDefault || rdna.localSize != oclLocalSizeDefault {
		t.Fatalf("rdna %+v", rdna)
	}
	t.Setenv("HACKME_OPENCL_NPT", "2")
	t.Setenv("HACKME_OPENCL_LOCAL", "0")
	over := oclTuningFor("AMD", "polaris10")
	if over.noncesPerThread != 2 || over.localSize != 0 {
		t.Fatalf("env override %+v", over)
	}
}
