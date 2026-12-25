package p2p

import (
	"fmt"
	"testing"
)

func TestLearnDiscoveredPeerCapsOnePrefix(t *testing.T) {
	t.Setenv("HACKME_P2P_ALLOW_PRIVATE_DISCOVERY", "1")
	m := NewManager("n1", nil, "", true, "", "ph1")
	m.maxPeers = 64
	for i := 1; i <= 16; i++ {
		peer := fmt.Sprintf("http://10.9.8.%d:8080", i)
		if !m.LearnDiscoveredPeer(peer) {
			t.Fatalf("peer %s should fit under the /24 cap", peer)
		}
	}
	if m.LearnDiscoveredPeer("http://10.9.8.200:8080") {
		t.Fatal("17th discovered peer in one /24 must be rejected")
	}
	if !m.LearnDiscoveredPeer("http://10.9.9.1:8080") {
		t.Fatal("a different /24 must still be learnable")
	}
}
