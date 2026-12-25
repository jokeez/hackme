package main

import "testing"

func TestPoolCreateIdentityStableOnRetry(t *testing.T) {
	id1, key1 := poolCreateIdentity("campaign", "", "", "rc20-e2e-20261226T000000Z")
	id2, key2 := poolCreateIdentity("campaign", "", "", "rc20-e2e-20261226T000000Z")
	if id1 == "" || key1 == "" || id1 != id2 || key1 != key2 {
		t.Fatalf("dig identity drifted: %q/%q vs %q/%q", id1, key1, id2, key2)
	}
	hid1, hkey1 := poolCreateIdentity("hunt", "hunt-rc20-stamp", "rc20-hunt-stamp", "ignored")
	hid2, hkey2 := poolCreateIdentity("hunt", "hunt-rc20-stamp", "rc20-hunt-stamp", "other")
	if hid1 != "hunt-rc20-stamp" || hid1 != hid2 || hkey1 != "rc20-hunt-stamp" || hkey1 != hkey2 {
		t.Fatalf("hunt identity %q/%q vs %q/%q", hid1, hkey1, hid2, hkey2)
	}
}
