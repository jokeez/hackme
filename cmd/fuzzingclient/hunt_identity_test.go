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
}
