package main

import "testing"

func TestHuntHarnessRemoteAgreesRejectsInventoryMismatch(t *testing.T) {
	cfg := map[string]any{
		"hunt_source_rel":        "inventory/target.c",
		"harness_content_sha256": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}
	err := huntHarnessRemoteAgrees(cfg, "inv", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if err == nil {
		t.Fatal("inventory sync adopted a remote blob that disagrees with the pin")
	}
}

func TestHuntHarnessRemoteAgreesAcceptsMatchingPin(t *testing.T) {
	sha := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	cfg := map[string]any{
		"hunt_source_rel":        "inventory/target.c",
		"harness_content_sha256": sha,
	}
	if err := huntHarnessRemoteAgrees(cfg, "inv", sha, sha); err != nil {
		t.Fatal(err)
	}
}

func TestHuntHarnessRemoteAgreesRejectsMissingRemoteSHA(t *testing.T) {
	if err := huntHarnessRemoteAgrees(map[string]any{}, "inv", "", ""); err == nil {
		t.Fatal("missing remote content sha must not attach")
	}
}
