package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hackme/internal/hunt"
)

func TestCoordinatorRefusesUncagedHuntStart(t *testing.T) {
	if hunt.BubblewrapWorking() {
		t.Skip("host can cage; uncaged fail-closed is asserted when bwrap cannot work")
	}
	bin := filepath.Join(t.TempDir(), "coordinator")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Env = coordinatorCageTestEnv()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build coordinator: %v\n%s", err, out)
	}
	assertCoordinatorRefusesUncagedStart(t, bin)
}

func coordinatorCageTestEnv() []string {
	out := make([]string, 0, len(os.Environ())+8)
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		if strings.HasPrefix(key, "HACKME_") {
			continue
		}
		out = append(out, item)
	}
	return out
}

func assertCoordinatorRefusesUncagedStart(t *testing.T, bin string) {
	t.Helper()
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	cmd.Env = append(coordinatorCageTestEnv(),
		"HACKME_COORDINATOR_ADDR=127.0.0.1:0",
		"HACKME_COORDINATOR_DB="+filepath.Join(dir, "coordinator.db"),
		"HACKME_COORDINATOR_ALLOW_INSECURE=1",
		"HACKME_COORDINATOR_REQUIRE_ADMIN_TOKEN=0",
		"HACKME_HUNT_ISOLATE_STRICT=0",
		"HACKME_HUNT_ISOLATE_REQUIRE=0",
		"HACKME_HUNT_BUILD_SANDBOX=0",
	)
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		t.Fatalf("coordinator stayed up without a working Hunt cage:\n%s", out)
	}
	if err == nil {
		t.Fatalf("coordinator exited 0 without a working Hunt cage:\n%s", out)
	}
	got := string(out)
	if !strings.Contains(got, "working bwrap cage") {
		t.Fatalf("coordinator must refuse uncaged Hunt start even with desk opt-out, got:\n%s", got)
	}
}
