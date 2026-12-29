package main

import "testing"

func TestHuntCreateIdentityStableOnRetry(t *testing.T) {
	id1, key1 := huntCreateIdentity("", "", "catalog hunt", "hunt_lite", "jsmn", "", "", "", "main")
	id2, key2 := huntCreateIdentity("", "", "catalog hunt", "hunt_lite", "jsmn", "", "", "", "main")
	if id1 == "" || key1 == "" || id1 != id2 || key1 != key2 {
		t.Fatalf("hunt create identity drifted: %q/%q vs %q/%q", id1, key1, id2, key2)
	}
	id3, key3 := huntCreateIdentity("hunt-explicit", "retry-key-1", "other", "hunt_lite", "jsmn", "", "", "", "main")
	if id3 != "hunt-explicit" || key3 != "retry-key-1" {
		t.Fatalf("explicit hunt identity %q/%q", id3, key3)
	}
	id4, _ := huntCreateIdentity("", "", "hire", "hunt_harness", "", "fuzz/a.c", "", "https://github.com/example/repo.git", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	id5, _ := huntCreateIdentity("", "", "hire", "hunt_harness", "", "fuzz/a.c", "", "https://github.com/example/repo.git", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	if id4 == id5 {
		t.Fatal("different commit pins must not reuse one paid hunt id")
	}
}

func TestHuntDiffCommitCLIRequiresCustomerInputs(t *testing.T) {
	err := huntDiffCommitCLI("packet", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "", "https://github.com/example/repo.git", "fuzz/target.c", "", "", "", "", "", nil)
	if err == nil {
		t.Fatal("commit diff without --input-hex must fail closed")
	}
	if err := huntDiffCommitCLI("packet", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "", "https://github.com/example/repo.git", "fuzz/target.c", "", "", "", "", "", []string{"7b7d"}); err != nil {
		t.Fatal(err)
	}
}
