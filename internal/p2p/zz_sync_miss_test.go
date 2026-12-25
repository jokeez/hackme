package p2p

import "testing"

func TestBuildSyncHintSkipsPeerWithEmptyWindow(t *testing.T) {
	m := NewManager("n1", nil, "", false, "", "ph")
	m.peers["http://10.0.0.9:8080"] = PeerStatus{PeerURL: "http://10.0.0.9:8080", Healthy: true, Height: 50, Tip: "t"}
	m.peers["http://10.0.0.8:8080"] = PeerStatus{PeerURL: "http://10.0.0.8:8080", Healthy: true, Height: 20, Tip: "u"}
	m.NoteSyncWindowEmpty("http://10.0.0.9:8080")
	h := m.BuildSyncHint(10, "local")
	if h.BestPeerURL != "http://10.0.0.8:8080" {
		t.Fatalf("best peer = %q", h.BestPeerURL)
	}
}
