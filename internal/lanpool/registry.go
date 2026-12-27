package lanpool

import (
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

const rigOnlineSec = 45

// Registry tracks workers that POST /api/push_work (LAN pool).
type Registry struct {
	mu   sync.Mutex
	rigs map[string]*entry
}

type entry struct {
	WorkerID       string
	Name           string
	HashrateGHS    float64
	LastSeen       time.Time
	IP             string
	SharesAccepted uint64
}

// NewRegistry creates an empty registry.
func NewRegistry() *Registry {
	return &Registry{rigs: make(map[string]*entry)}
}

// Upsert merges a heartbeat from a worker.
func (reg *Registry) Upsert(remoteAddr string, b PushWorkBody) error {
	id, name, err := checkPushWorkIdentity(b)
	if err != nil {
		return err
	}
	// Always derive IP from the HTTP peer — never trust client-supplied body.ip (lan_peer poison).
	ip := hostFromRemoteAddr(remoteAddr)
	reg.mu.Lock()
	defer reg.mu.Unlock()
	e, ok := reg.rigs[id]
	if !ok {
		if len(reg.rigs) >= MaxRigs {
			return fmt.Errorf("rig limit reached")
		}
		e = &entry{WorkerID: id}
		reg.rigs[id] = e
	} else if e.IP != "" && ip != "" && e.IP != ip && time.Since(e.LastSeen) < rigOnlineSec*time.Second {
		// Shared worker token is not proof of this rig. While the rig is still
		// heartbeating, a different peer must not rewrite name, hashrate, or shares.
		// An offline rig may rebind after a network change.
		// A loopback address is the local reverse proxy, not the miner. Allow the
		// first real client IP to replace it while the rig is still heartbeating.
		if !loopbackHost(e.IP) {
			return fmt.Errorf("worker_ip_mismatch")
		}
	}
	e.Name = name
	if b.HashrateGHS > 0 {
		gh := b.HashrateGHS
		if gh > 1_000_000 {
			gh = 1_000_000
		}
		e.HashrateGHS = gh
	}
	e.IP = ip
	e.LastSeen = time.Now()
	// shares_accepted in the body is client-declared. Count only the submit path's
	// ShareAccepted flag, which the coordinator sets after a verified submit.
	if b.ShareAccepted != nil && *b.ShareAccepted {
		e.SharesAccepted++
	}
	return nil
}

// SetRigLastSeen updates LastSeen (for tests).
func (reg *Registry) SetRigLastSeen(workerID string, t time.Time) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if e, ok := reg.rigs[workerID]; ok {
		e.LastSeen = t
	}
}

// IP returns the last peer address recorded for workerID.
func (reg *Registry) IP(workerID string) string {
	if reg == nil {
		return ""
	}
	workerID = strings.TrimSpace(workerID)
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if e, ok := reg.rigs[workerID]; ok {
		return strings.TrimSpace(e.IP)
	}
	return ""
}

// List returns a snapshot for metrics / network stats.
func (reg *Registry) List() []MetricsRow {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	now := time.Now()
	out := make([]MetricsRow, 0, len(reg.rigs))
	for _, e := range reg.rigs {
		online := now.Sub(e.LastSeen) < rigOnlineSec*time.Second
		out = append(out, MetricsRow{
			WorkerID:       e.WorkerID,
			Name:           e.Name,
			HashrateGHS:    e.HashrateGHS,
			LastSeenUnix:   e.LastSeen.Unix(),
			IP:             e.IP,
			Online:         online,
			Source:         "remote",
			SharesAccepted: e.SharesAccepted,
		})
	}
	return out
}

// ListOnline returns only online workers for live dashboards.
func (reg *Registry) ListOnline() []MetricsRow {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	now := time.Now()
	out := make([]MetricsRow, 0, len(reg.rigs))
	for _, e := range reg.rigs {
		online := now.Sub(e.LastSeen) < rigOnlineSec*time.Second
		if !online {
			continue
		}
		out = append(out, MetricsRow{
			WorkerID:       e.WorkerID,
			Name:           e.Name,
			HashrateGHS:    e.HashrateGHS,
			LastSeenUnix:   e.LastSeen.Unix(),
			IP:             e.IP,
			Online:         true,
			Source:         "remote",
			SharesAccepted: e.SharesAccepted,
		})
	}
	return out
}

// PruneOlderThan removes workers not seen for maxAge and returns removed worker IDs.
func (reg *Registry) PruneOlderThan(maxAge time.Duration) []string {
	if maxAge <= 0 {
		return nil
	}
	reg.mu.Lock()
	defer reg.mu.Unlock()
	cutoff := time.Now().Add(-maxAge)
	var removed []string
	for id, e := range reg.rigs {
		if e.LastSeen.Before(cutoff) {
			delete(reg.rigs, id)
			removed = append(removed, id)
		}
	}
	return removed
}

// SeedFromDBRow restores one row without bumping LastSeen clock (startup load).
func (reg *Registry) SeedFromDBRow(workerID, name string, gh float64, lastSeenUnix int64, ip string, shares uint64) {
	id := strings.TrimSpace(workerID)
	if !ValidWorkerID(id) {
		return
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = id
	} else if !ValidRigName(name) {
		name = id
	}
	reg.mu.Lock()
	defer reg.mu.Unlock()
	e, ok := reg.rigs[id]
	if !ok {
		e = &entry{WorkerID: id}
		reg.rigs[id] = e
	}
	e.Name = name
	if gh > 0 {
		e.HashrateGHS = gh
	}
	e.IP = ip
	e.SharesAccepted = shares
	if lastSeenUnix > 0 {
		e.LastSeen = time.Unix(lastSeenUnix, 0)
	} else {
		e.LastSeen = time.Unix(0, 0)
	}
}

// RowForPersist returns DB fields after Upsert (for SQLite).
func (reg *Registry) RowForPersist(workerID string) (name string, gh float64, lastUnix int64, ip string, shares uint64, ok bool) {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	e, ok := reg.rigs[strings.TrimSpace(workerID)]
	if !ok {
		return "", 0, 0, "", 0, false
	}
	return e.Name, e.HashrateGHS, e.LastSeen.Unix(), e.IP, e.SharesAccepted, true
}

func hostFromRemoteAddr(remote string) string {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		return strings.Trim(remote, "[]")
	}
	return host
}

func loopbackHost(ip string) bool {
	parsed := net.ParseIP(strings.Trim(strings.TrimSpace(ip), "[]"))
	return parsed != nil && parsed.IsLoopback()
}
