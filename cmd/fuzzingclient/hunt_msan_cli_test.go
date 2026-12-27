package main

import (
	"strings"
	"testing"
)

func TestHuntCreateMSANPoolFailClosed(t *testing.T) {
	if _, err := huntCreatePoolDistributed("hunt_msan", true); err == nil || !strings.Contains(err.Error(), "--pool") {
		t.Fatalf("hunt_msan --pool must fail closed: %v", err)
	}
	if _, err := huntCreatePoolDistributed("msan", true); err == nil {
		t.Fatal("msan alias --pool must fail closed")
	}
	pool, err := huntCreatePoolDistributed("hunt_msan", false)
	if err != nil || pool {
		t.Fatalf("hunt_msan --pool=false: pool=%v err=%v", pool, err)
	}
}

func TestHuntCreateASANPoolUnchanged(t *testing.T) {
	pool, err := huntCreatePoolDistributed("hunt_lite", true)
	if err != nil || !pool {
		t.Fatalf("default ASAN pool=%v err=%v", pool, err)
	}
	pool, err = huntCreatePoolDistributed("hunt_standard", false)
	if err != nil || pool {
		t.Fatalf("ASAN --pool=false: pool=%v err=%v", pool, err)
	}
}
