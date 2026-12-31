package lanpool

// MetricsRow is one rig for /api/metrics.mining_rigs and pool tables.
type MetricsRow struct {
	WorkerID       string  `json:"worker_id"`
	Name           string  `json:"name"`
	HashrateGHS    float64 `json:"hashrate_gh_s"`
	LastSeenUnix   int64   `json:"last_seen_unix"`
	IP             string  `json:"ip"`
	Online         bool    `json:"online"`
	Source         string  `json:"source"` // "local" | "remote" | "local-gpu"
	GPUBackend     string  `json:"gpu_backend,omitempty"`
	GPUTempC       float64 `json:"gpu_temp_c,omitempty"`
	SharesAccepted uint64  `json:"shares_accepted,omitempty"`
}

// NetworkStatsResponse is GET /api/network/stats.
type NetworkStatsResponse struct {
	TotalMiners       int             `json:"total_miners"`
	GlobalHashrateTHS float64         `json:"global_hashrate_th_s"`
	PeerConnections   int             `json:"peer_connections"`
	TopMiners         []string        `json:"top_miners"`
	ActiveRigs        []NetworkRigRow `json:"active_rigs"`
	GlobalMock        bool            `json:"global_mock"`
	Note              string          `json:"note,omitempty"`
	// Public pool headline fields. When set, global_hashrate_th_s is delivered
	// verified share work, not a board/device Σ. Device Σ stays on the device field.
	PoolHashrateGHS          float64 `json:"pool_hashrate_gh_s,omitempty"`
	PoolHashrateGHSDelivered float64 `json:"pool_hashrate_gh_s_delivered,omitempty"`
	PoolHashrateGHSDevice    float64 `json:"pool_hashrate_gh_s_device,omitempty"`
	PoolHashrateKind         string  `json:"pool_hashrate_kind,omitempty"`
	PoolHashrateNote         string  `json:"pool_hashrate_note,omitempty"`
	// WorkersKeys is set on a public response after rig ids are re-keyed.
	// A second redaction pass must keep those ids. Hashing a pseudonym again
	// would split the network board from the public worker board.
	WorkersKeys string `json:"workers_keys,omitempty"`
}

// NetworkRigRow is one fleet row in network stats.
type NetworkRigRow struct {
	MetricsRow
	Simulated bool `json:"simulated,omitempty"`
}
