package hms

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"hackme/internal/pathsafe"
)

const (
	OrderStatusDraft     = "draft"
	OrderStatusUploading = "uploading"
	OrderStatusStored    = "stored"
	OrderStatusFailed    = "failed"
	OrderStatusCancelled = "cancelled"
	OrderStatusExpired   = "expired"

	maxMarketChunkBytes = 8 << 20  // 8 MiB per upload
	minMarketChunkBytes = 64 << 10 // 64 KiB — blocks 1-byte × 1e6 chunk-index DoS
	// Hard ceiling carried from the old chunk_index check. Paid plans cannot
	// exceed it even when size_plan/min would allow more rows.
	maxMarketChunkCount = 1_000_000
)

// StorageOrder is a client backup job on the HMS lane.
type StorageOrder struct {
	OrderID       string  `json:"order_id"`
	Label         string  `json:"label"`
	ClientRef     string  `json:"client_ref"`
	SizePlanBytes int64   `json:"size_plan_bytes"`
	BytesUploaded int64   `json:"bytes_uploaded"`
	ChunkCount    int     `json:"chunk_count"`
	Status        string  `json:"status"`
	QuoteHash     string  `json:"quote_hash,omitempty"`
	PrepaidHMC    float64 `json:"prepaid_hmc,omitempty"`
	RetentionDays int     `json:"retention_days,omitempty"`
	PaymentID     string  `json:"payment_id,omitempty"`
	HealthStatus  string  `json:"health_status,omitempty"`
	HealthDetail  string  `json:"health_detail,omitempty"`
	CreatedUnix   int64   `json:"created_unix"`
	UpdatedUnix   int64   `json:"updated_unix"`
}

// CreateStorageOrder opens a market order; upload_token returned once (not in list API).
type CreateStorageOrderResult struct {
	Order         StorageOrder `json:"order"`
	UploadToken   string       `json:"upload_token"`
	UploadURL     string       `json:"upload_url"`
	ChunkMaxBytes int          `json:"chunk_max_bytes"`
	Quote         *MarketQuote `json:"quote,omitempty"`
}

func marketDataRoot() string {
	if v := strings.TrimSpace(os.Getenv("HMS_MARKET_DATA_DIR")); v != "" {
		return v
	}
	return "data/hms_market"
}

func marketStorageRoot() string {
	if v := strings.TrimSpace(os.Getenv("HMS_MARKET_STORAGE_ROOT")); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv("HACKME_STORAGE_ROOT"))
}

// CreateStorageOrder registers a paid backup order (quote + payment_id required unless pilot skip).
// Paid path is fail-closed: HMAC secret must be configured and payment_proof must verify
// (payment_id alone is never proof of debit). Pilot skip requires allowInsecurePilot
// (HTTP RemoteAddr loopback) plus explicit insecure/skip env flags.
func (c *Coordinator) CreateStorageOrder(label, clientRef string, sizePlanBytes int64, retentionDays int, quoteHash, paymentID, paymentProof string, allowInsecurePilot bool) (*CreateStorageOrderResult, error) {
	label = strings.TrimSpace(label)
	clientRef = strings.TrimSpace(clientRef)
	if label == "" {
		label = "backup"
	}
	if len(label) > 64 {
		return nil, errors.New("label too long (max 64)")
	}
	if sizePlanBytes < 0 {
		sizePlanBytes = 0
	}
	paymentID = strings.TrimSpace(paymentID)
	quoteHash = strings.TrimSpace(quoteHash)
	paymentProof = strings.TrimSpace(paymentProof)
	pilotSkip := allowInsecurePilot && PilotPaymentSkipAllowed()
	var q *MarketQuote
	var err error
	if pilotSkip && paymentID == "" {
		paymentID = "pilot-" + randomHex(6)
		q, err = QuoteStorageOrder(sizePlanBytes, retentionDays)
		if err != nil {
			return nil, err
		}
		quoteHash = q.QuoteHash
	} else {
		if paymentID == "" {
			return nil, errors.New("payment_id required (pay via node wallet first)")
		}
		q, err = VerifyQuoteHash(sizePlanBytes, retentionDays, quoteHash)
		if err != nil {
			return nil, err
		}
		if MarketPaymentHMACSecret() == "" {
			return nil, errors.New("payment HMAC secret not configured (fail-closed)")
		}
		if err := VerifyMarketPaymentProof(paymentID, quoteHash, paymentProof, q.TotalDebitHMC); err != nil {
			return nil, err
		}
		var existing string
		err = c.db.QueryRow(`SELECT order_id FROM hms_orders WHERE payment_id=?`, paymentID).Scan(&existing)
		if err == nil {
			// D08: idempotent replay — same order; reissue upload token while draft/uploading
			// so a lost first response can still finish the purchase upload.
			ord, gerr := c.GetStorageOrder(existing)
			if gerr != nil {
				return nil, gerr
			}
			out := &CreateStorageOrderResult{
				Order:         *ord,
				UploadURL:     "/api/market/orders/" + existing + "/upload",
				ChunkMaxBytes: maxMarketChunkBytes,
				Quote:         q,
			}
			if tok, rerr := c.reissueUploadTokenIfActive(existing, ord.Status); rerr != nil {
				return nil, rerr
			} else if tok != "" {
				out.UploadToken = tok
			}
			return out, nil
		}
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
	}
	if _, err := c.EnsureCapacity(RequiredCapacityBytes(sizePlanBytes)); err != nil {
		return nil, err
	}
	orderID := "ord-" + randomHex(8)
	token := randomHex(16)
	tokenAtRest := hashUploadToken(token)
	now := time.Now().Unix()
	_, err = c.db.Exec(`INSERT INTO hms_orders(order_id, label, client_ref, upload_token, size_plan_bytes, status, quote_hash, prepaid_hmc, retention_days, payment_id, created_unix, updated_unix)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		orderID, label, clientRef, tokenAtRest, sizePlanBytes, OrderStatusDraft, quoteHash, q.TotalDebitHMC, q.RetentionDays, paymentID, now, now)
	if err != nil {
		return nil, err
	}
	return &CreateStorageOrderResult{
		Order: StorageOrder{
			OrderID: orderID, Label: label, ClientRef: clientRef,
			SizePlanBytes: sizePlanBytes, Status: OrderStatusDraft,
			QuoteHash: quoteHash, PrepaidHMC: q.TotalDebitHMC, RetentionDays: q.RetentionDays,
			PaymentID: paymentID, CreatedUnix: now, UpdatedUnix: now,
		},
		UploadToken:   token,
		UploadURL:     "/api/market/orders/" + orderID + "/upload",
		ChunkMaxBytes: maxMarketChunkBytes,
		Quote:         q,
	}, nil
}

// ListStorageOrders returns recent orders (no upload tokens).
func (c *Coordinator) ListStorageOrders(limit int) ([]StorageOrder, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, err := c.db.Query(`SELECT order_id, label, client_ref, size_plan_bytes, bytes_uploaded, chunk_count, status,
		quote_hash, prepaid_hmc, retention_days, payment_id, health_status, health_detail, created_unix, updated_unix
		FROM hms_orders ORDER BY created_unix DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StorageOrder
	for rows.Next() {
		var o StorageOrder
		if err := rows.Scan(&o.OrderID, &o.Label, &o.ClientRef, &o.SizePlanBytes, &o.BytesUploaded, &o.ChunkCount, &o.Status,
			&o.QuoteHash, &o.PrepaidHMC, &o.RetentionDays, &o.PaymentID, &o.HealthStatus, &o.HealthDetail, &o.CreatedUnix, &o.UpdatedUnix); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// GetStorageOrder fetches one order.
func (c *Coordinator) GetStorageOrder(orderID string) (*StorageOrder, error) {
	var o StorageOrder
	err := c.db.QueryRow(`SELECT order_id, label, client_ref, size_plan_bytes, bytes_uploaded, chunk_count, status,
		quote_hash, prepaid_hmc, retention_days, payment_id, health_status, health_detail, created_unix, updated_unix
		FROM hms_orders WHERE order_id=?`, orderID).
		Scan(&o.OrderID, &o.Label, &o.ClientRef, &o.SizePlanBytes, &o.BytesUploaded, &o.ChunkCount, &o.Status,
			&o.QuoteHash, &o.PrepaidHMC, &o.RetentionDays, &o.PaymentID, &o.HealthStatus, &o.HealthDetail, &o.CreatedUnix, &o.UpdatedUnix)
	if err == sql.ErrNoRows {
		return nil, errors.New("order not found")
	}
	if err != nil {
		return nil, err
	}
	return &o, nil
}

// CancelStorageOrder stops an active market order (draft/uploading/stored/degraded).
// Idempotent on already-cancelled/expired/failed. Clears the upload token and
// purges chunk files plus lane rows so quota is reclaimed (not token-only).
func (c *Coordinator) CancelStorageOrder(orderID string) (*StorageOrder, error) {
	orderID = strings.TrimSpace(orderID)
	if orderID == "" {
		return nil, errors.New("order_id required")
	}
	unlock := c.lockOrder(orderID)
	defer unlock()
	o, err := c.GetStorageOrder(orderID)
	if err != nil {
		return nil, err
	}
	switch strings.TrimSpace(strings.ToLower(o.Status)) {
	case OrderStatusCancelled, OrderStatusExpired:
		if err := c.purgeOrderStorage(orderID); err != nil {
			return nil, err
		}
		return c.GetStorageOrder(orderID)
	case OrderStatusFailed:
		return o, nil
	}
	now := time.Now().Unix()
	res, err := c.db.Exec(`UPDATE hms_orders SET status=?, upload_token='', health_status=?, health_detail=?, updated_unix=?
		WHERE order_id=? AND status NOT IN (?,?,?)`,
		OrderStatusCancelled, HealthFailed, "cancelled by customer", now, orderID,
		OrderStatusCancelled, OrderStatusExpired, OrderStatusFailed)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Lost a race to another cancel/fail/expire — return current row.
		return c.GetStorageOrder(orderID)
	}
	if err := c.purgeOrderStorage(orderID); err != nil {
		return nil, err
	}
	_ = c.refreshOrderHealth()
	return c.GetStorageOrder(orderID)
}

// CompleteStorageOrder seals an uploading/draft order as stored under the same
// per-order lock as UploadOrderChunk (upload_token kept for restore downloads).
func (c *Coordinator) CompleteStorageOrder(orderID, uploadToken string) (*StorageOrder, error) {
	orderID = strings.TrimSpace(orderID)
	if orderID == "" {
		return nil, errors.New("order_id required")
	}
	unlock := c.lockOrder(orderID)
	defer unlock()
	if err := c.verifyUploadToken(orderID, uploadToken); err != nil {
		return nil, err
	}
	var chunkCount int
	_ = c.db.QueryRow(`SELECT COUNT(*) FROM hms_order_chunks WHERE order_id=?`, orderID).Scan(&chunkCount)
	if chunkCount < 1 {
		return nil, errors.New("no chunks uploaded")
	}
	now := time.Now().Unix()
	res, err := c.db.Exec(`UPDATE hms_orders SET status=?, updated_unix=?
		WHERE order_id=? AND status NOT IN (?,?,?) AND upload_token<>''`,
		OrderStatusStored, now, orderID, OrderStatusCancelled, OrderStatusExpired, OrderStatusFailed)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var cur string
		_ = c.db.QueryRow(`SELECT status FROM hms_orders WHERE order_id=?`, orderID).Scan(&cur)
		cur = strings.TrimSpace(strings.ToLower(cur))
		if cur == OrderStatusStored {
			return c.GetStorageOrder(orderID)
		}
		return nil, errors.New("order is cancelled or failed")
	}
	_ = c.refreshOrderHealth()
	return c.GetStorageOrder(orderID)
}

func (c *Coordinator) verifyUploadToken(orderID, token string) error {
	var stored string
	err := c.db.QueryRow(`SELECT upload_token FROM hms_orders WHERE order_id=?`, orderID).Scan(&stored)
	if err == sql.ErrNoRows {
		return errors.New("order not found")
	}
	if err != nil {
		return err
	}
	return matchUploadToken(stored, token)
}

// reissueUploadTokenIfActive rotates the bearer upload token for draft/uploading
// orders so an idempotent CreateStorageOrder replay can finish upload (D08).
// Stored/cancelled/expired orders get no new token.
func (c *Coordinator) reissueUploadTokenIfActive(orderID, status string) (string, error) {
	status = strings.TrimSpace(strings.ToLower(status))
	switch status {
	case OrderStatusDraft, OrderStatusUploading:
	default:
		return "", nil
	}
	token := randomHex(16)
	now := time.Now().Unix()
	res, err := c.db.Exec(`UPDATE hms_orders SET upload_token=?, updated_unix=?
		WHERE order_id=? AND status IN (?,?)`,
		hashUploadToken(token), now, orderID, OrderStatusDraft, OrderStatusUploading)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return "", nil
	}
	return token, nil
}

// PickStorageWorker chooses an online storage worker with the most free quota headroom.
func (c *Coordinator) PickStorageWorker() (string, error) {
	cutoff := c.workerOnlineCutoff()
	var workerID string
	var quota int
	var chunks int
	err := c.db.QueryRow(`
		SELECT w.worker_id, w.quota_gb, COALESCE((SELECT COUNT(*) FROM hms_chunks c WHERE c.worker_id=w.worker_id),0)
		FROM hms_workers w
		WHERE w.role='storage' AND w.quota_gb > 0 AND w.last_seen_unix >= ?
		AND (w.quota_gb * 1073741824 - COALESCE((SELECT SUM(size) FROM hms_chunks c2 WHERE c2.worker_id=w.worker_id),0)) > 0
		ORDER BY (w.quota_gb * 1073741824 - COALESCE((SELECT SUM(size) FROM hms_chunks c2 WHERE c2.worker_id=w.worker_id),0)) DESC
		LIMIT 1`, cutoff).Scan(&workerID, &quota, &chunks)
	if err == sql.ErrNoRows {
		return "", errors.New("no storage workers with free quota — start workerstorage first")
	}
	if err != nil {
		return "", err
	}
	_ = quota
	_ = chunks
	return workerID, nil
}

// UploadOrderChunk stores ciphertext and registers chunk on the lane.
// Status must be draft|uploading under the same per-order lock as Complete/Cancel;
// file writes and chunk DB mutation are refused otherwise (no TOCTOU reopen of stored).
func (c *Coordinator) UploadOrderChunk(orderID, uploadToken string, chunkIndex int, ciphertext []byte) (map[string]any, error) {
	orderID = strings.TrimSpace(orderID)
	unlock := c.lockOrder(orderID)
	defer unlock()
	if err := c.verifyUploadToken(orderID, uploadToken); err != nil {
		return nil, err
	}
	if chunkIndex < 0 || chunkIndex >= maxMarketChunkCount {
		return nil, errors.New("invalid chunk_index")
	}
	if len(ciphertext) == 0 {
		return nil, errors.New("empty ciphertext")
	}
	if len(ciphertext) > maxMarketChunkBytes {
		return nil, fmt.Errorf("chunk exceeds %d bytes", maxMarketChunkBytes)
	}
	var sizePlan, uploaded int64
	if err := c.db.QueryRow(`SELECT size_plan_bytes, bytes_uploaded FROM hms_orders WHERE order_id=?`, orderID).Scan(&sizePlan, &uploaded); err != nil {
		return nil, err
	}
	var prevSize int64
	_ = c.db.QueryRow(`SELECT COALESCE(size,0) FROM hms_order_chunks WHERE order_id=? AND chunk_index=?`, orderID, chunkIndex).Scan(&prevSize)
	if chunkIndex >= maxMarketChunksForPlan(sizePlan) {
		return nil, errors.New("invalid chunk_index")
	}
	if err := checkMarketChunkSize(sizePlan, uploaded, prevSize, len(ciphertext)); err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	// CAS claim: only draft|uploading may mutate files/chunks (same lock as complete).
	claim, err := c.db.Exec(`UPDATE hms_orders SET status=?, updated_unix=?
		WHERE order_id=? AND status IN (?,?) AND upload_token<>''`,
		OrderStatusUploading, now, orderID, OrderStatusDraft, OrderStatusUploading)
	if err != nil {
		return nil, err
	}
	if n, _ := claim.RowsAffected(); n == 0 {
		var curStatus string
		_ = c.db.QueryRow(`SELECT status FROM hms_orders WHERE order_id=?`, orderID).Scan(&curStatus)
		curStatus = strings.TrimSpace(strings.ToLower(curStatus))
		if curStatus == "" {
			return nil, errors.New("order not found")
		}
		return nil, errors.New("order is " + curStatus)
	}
	newUploaded := uploaded - prevSize + int64(len(ciphertext))
	if sizePlan > 0 && newUploaded > sizePlan {
		return nil, errors.New("upload exceeds order size plan")
	}
	additional := int64(len(ciphertext)) - prevSize
	if additional > 0 {
		if _, err := c.EnsureCapacity(RequiredCapacityBytes(additional)); err != nil {
			return nil, err
		}
	}
	replicaN := marketReplicaCount()
	workers, err := c.PickStorageWorkers(replicaN)
	if err != nil {
		return nil, err
	}
	workerID := workers[0]
	sum := sha256.Sum256(ciphertext)
	chunkID := fmt.Sprintf("%s-c%06d", orderID, chunkIndex)

	var written []string
	for _, wid := range workers {
		if err := c.writeMarketChunkFile(wid, chunkID, ciphertext); err != nil {
			continue
		}
		written = append(written, wid)
	}
	if len(written) == 0 {
		return nil, errors.New("failed to write chunk to any storage host")
	}
	warnDegraded := len(written) < replicaN
	if err := c.AssignMarketChunk(chunkID, written[0], sum[:], uint64(len(ciphertext)), nil); err != nil {
		return nil, err
	}
	if err := c.recordChunkReplicas(orderID, chunkIndex, written); err != nil {
		return nil, err
	}
	_, err = c.db.Exec(`INSERT INTO hms_order_chunks(order_id, chunk_index, chunk_id, worker_id, size, ciphertext_sha256, replica_count, created_unix)
		VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(order_id, chunk_index) DO UPDATE SET chunk_id=excluded.chunk_id, worker_id=excluded.worker_id, size=excluded.size,
		ciphertext_sha256=excluded.ciphertext_sha256, replica_count=excluded.replica_count, created_unix=excluded.created_unix`,
		orderID, chunkIndex, chunkID, workerID, len(ciphertext), sum[:], len(written), now)
	if err != nil {
		return nil, err
	}
	for _, wid := range written {
		c.recordReplicaHealth(orderID, chunkIndex, wid, true)
	}
	status := OrderStatusUploading
	health := HealthOK
	detail := ""
	if warnDegraded {
		health = HealthDegraded
		detail = fmt.Sprintf("replica shortfall %d/%d — repair will backfill when workers online", len(written), replicaN)
	}
	res, err := c.db.Exec(`UPDATE hms_orders SET
		bytes_uploaded=(SELECT COALESCE(SUM(size),0) FROM hms_order_chunks WHERE order_id=?),
		chunk_count=(SELECT COUNT(*) FROM hms_order_chunks WHERE order_id=?),
		status=?, health_status=?, health_detail=?, updated_unix=?
		WHERE order_id=? AND status IN (?,?) AND upload_token<>''`,
		orderID, orderID, status, health, detail, now, orderID,
		OrderStatusDraft, OrderStatusUploading)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, errors.New("order is stored, cancelled, or failed")
	}
	return map[string]any{
		"ok":             true,
		"order_id":       orderID,
		"chunk_id":       chunkID,
		"chunk_index":    chunkIndex,
		"worker_id":      workerID,
		"replica_count":  len(written),
		"replica_hosts":  written,
		"replica_target": replicaN,
		"degraded":       warnDegraded,
		"size":           len(ciphertext),
		"sha256":         encodeHex(sum[:]),
	}, nil
}

// StoreAssignedChunk keeps a coordinator copy of a worker-registered chunk so
// later PoSt challenges can compute the expected sector proof.
func (c *Coordinator) StoreAssignedChunk(workerID, chunkID string, ciphertext []byte) error {
	return c.writeMarketChunkFile(workerID, chunkID, ciphertext)
}

func (c *Coordinator) writeMarketChunkFile(workerID, chunkID string, ciphertext []byte) error {
	if err := c.pushChunkToWorkerEndpoint(workerID, chunkID, ciphertext); err != nil {
		if requireRemotePush() {
			return err
		}
		// Soft-fail remote push when not required; same-host path still applies.
	}
	// Drop into worker storage dir when configured (pilot same-host).
	if root := marketStorageRoot(); root != "" {
		p := filepathJoinMarket(root, workerID, chunkID+".dat")
		if p == "" {
			return fmt.Errorf("invalid market storage path")
		}
		safe, ok := pathsafe.Allow(p)
		if !ok || !pathsafe.AbsRE.MatchString(safe) {
			return fmt.Errorf("invalid market storage path")
		}
		dir, ok := pathsafe.DirAllow(safe)
		if !ok || !pathsafe.AbsRE.MatchString(dir) {
			return fmt.Errorf("invalid market storage dir")
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if !pathsafe.AbsRE.MatchString(safe) {
			return fmt.Errorf("invalid market storage path")
		}
		if err := os.WriteFile(safe, ciphertext, 0o600); err != nil {
			return err
		}
	}
	// Always keep coordinator copy for restore API later.
	p := filepathJoinMarket(marketDataRoot(), workerID, chunkID+".dat")
	if p == "" {
		return fmt.Errorf("invalid market data path")
	}
	safe, ok := pathsafe.Allow(p)
	if !ok || !pathsafe.AbsRE.MatchString(safe) {
		return fmt.Errorf("invalid market data path")
	}
	dir, ok := pathsafe.DirAllow(safe)
	if !ok || !pathsafe.AbsRE.MatchString(dir) {
		return fmt.Errorf("invalid market data dir")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if !pathsafe.AbsRE.MatchString(safe) {
		return fmt.Errorf("invalid market data path")
	}
	return os.WriteFile(safe, ciphertext, 0o600)
}

// ListOrderChunks returns chunk metadata for restore.
func (c *Coordinator) ListOrderChunks(orderID string) ([]map[string]any, error) {
	rows, err := c.db.Query(`SELECT chunk_index, chunk_id, worker_id, size, replica_count FROM hms_order_chunks WHERE order_id=? ORDER BY chunk_index`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var idx, replicaCount int
		var chunkID, workerID string
		var size int64
		if err := rows.Scan(&idx, &chunkID, &workerID, &size, &replicaCount); err != nil {
			return nil, err
		}
		replicas, _ := c.listChunkReplicaWorkers(orderID, idx)
		out = append(out, map[string]any{
			"chunk_index": idx, "chunk_id": chunkID, "worker_id": workerID, "size": size,
			"replica_count": replicaCount, "replica_hosts": replicas,
		})
	}
	return out, rows.Err()
}

// DownloadOrderChunk returns encrypted bytes for restore (upload token required).
func (c *Coordinator) DownloadOrderChunk(orderID, uploadToken string, chunkIndex int) ([]byte, string, error) {
	if err := c.verifyUploadToken(orderID, uploadToken); err != nil {
		return nil, "", err
	}
	var chunkID string
	err := c.db.QueryRow(`SELECT chunk_id FROM hms_order_chunks WHERE order_id=? AND chunk_index=?`, orderID, chunkIndex).
		Scan(&chunkID)
	if err == sql.ErrNoRows {
		return nil, "", errors.New("chunk not found")
	}
	if err != nil {
		return nil, "", err
	}
	workers, err := c.listChunkReplicaWorkers(orderID, chunkIndex)
	if err != nil {
		return nil, "", err
	}
	var sawFile bool
	for _, workerID := range workers {
		if _, err := c.readMarketChunkFile(workerID, chunkID); err == nil {
			sawFile = true
		}
		b, err := c.readVerifiedMarketChunkFile(workerID, chunkID)
		if err == nil {
			return b, chunkID, nil
		}
	}
	if sawFile {
		return nil, "", errors.New("chunk integrity mismatch")
	}
	return nil, "", errors.New("chunk file missing on all replicas")
}

// MarketStats for dashboard.
func (c *Coordinator) MarketStats() map[string]any {
	var total, active int
	_ = c.db.QueryRow(`SELECT COUNT(*) FROM hms_orders`).Scan(&total)
	_ = c.db.QueryRow(`SELECT COUNT(*) FROM hms_orders WHERE status IN ('uploading','stored')`).Scan(&active)
	pol := MarketPricingPolicySnapshot()
	capSnap, _ := c.NetworkCapacity()
	return map[string]any{
		"orders_total":       total,
		"orders_active":      active,
		"chunk_max_bytes":    maxMarketChunkBytes,
		"replica_target":     marketReplicaCount(),
		"market_policy_hash": pol.PolicyHash,
		"pricing":            pol,
		"capacity":           capSnap,
	}
}

// maxMarketChunksForPlan is ceil(size_plan / min chunk), at least 1, capped
// so a client cannot open 1e6 tiny chunk rows against a small plan.
func maxMarketChunksForPlan(sizePlan int64) int {
	if sizePlan <= 0 {
		return 1
	}
	n := (sizePlan + int64(minMarketChunkBytes) - 1) / int64(minMarketChunkBytes)
	if n < 1 {
		n = 1
	}
	if n > maxMarketChunkCount {
		n = maxMarketChunkCount
	}
	return int(n)
}

// checkMarketChunkSize rejects sub-minimum pieces while the order still has
// room for a full minimum chunk. The tail is allowed when the remaining plan
// is itself smaller than the minimum (small orders and the final partial).
func checkMarketChunkSize(sizePlan, uploaded, prevSize int64, n int) error {
	if n >= minMarketChunkBytes {
		return nil
	}
	committed := uploaded - prevSize
	if committed < 0 {
		committed = 0
	}
	remaining := sizePlan - committed
	if sizePlan <= 0 || remaining >= int64(minMarketChunkBytes) {
		return fmt.Errorf("chunk below minimum %d bytes", minMarketChunkBytes)
	}
	return nil
}

// purgeOrderStorage deletes chunk bytes, replica rows, and lane chunk metadata
// so cancelled/expired orders stop occupying worker quota.
func (c *Coordinator) purgeOrderStorage(orderID string) error {
	orderID = strings.TrimSpace(orderID)
	if orderID == "" {
		return errors.New("order_id required")
	}
	type loc struct {
		workerID string
		chunkID  string
	}
	seen := map[loc]struct{}{}
	var locs []loc
	add := func(workerID, chunkID string) {
		workerID = strings.TrimSpace(workerID)
		chunkID = strings.TrimSpace(chunkID)
		if workerID == "" || chunkID == "" {
			return
		}
		key := loc{workerID, chunkID}
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		locs = append(locs, key)
	}
	rows, err := c.db.Query(`SELECT worker_id, chunk_id FROM hms_order_chunks WHERE order_id=?`, orderID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var workerID, chunkID string
		if err := rows.Scan(&workerID, &chunkID); err != nil {
			_ = rows.Close()
			return err
		}
		add(workerID, chunkID)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	repRows, err := c.db.Query(`SELECT r.worker_id, c.chunk_id FROM hms_order_chunk_replicas r
		JOIN hms_order_chunks c ON c.order_id=r.order_id AND c.chunk_index=r.chunk_index
		WHERE r.order_id=?`, orderID)
	if err != nil {
		return err
	}
	for repRows.Next() {
		var workerID, chunkID string
		if err := repRows.Scan(&workerID, &chunkID); err != nil {
			_ = repRows.Close()
			return err
		}
		add(workerID, chunkID)
	}
	if err := repRows.Err(); err != nil {
		_ = repRows.Close()
		return err
	}
	_ = repRows.Close()

	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	rollback := true
	defer func() {
		if rollback {
			_ = tx.Rollback()
		}
	}()
	if _, err := tx.Exec(`DELETE FROM hms_challenges WHERE chunk_id IN (SELECT chunk_id FROM hms_order_chunks WHERE order_id=?)`, orderID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM hms_chunks WHERE chunk_id IN (SELECT chunk_id FROM hms_order_chunks WHERE order_id=?)`, orderID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM hms_replica_health WHERE order_id=?`, orderID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM hms_repair_log WHERE order_id=?`, orderID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM hms_order_chunk_replicas WHERE order_id=?`, orderID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM hms_order_chunks WHERE order_id=?`, orderID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE hms_orders SET bytes_uploaded=0, chunk_count=0, upload_token='' WHERE order_id=?`, orderID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	rollback = false
	for _, l := range locs {
		removeMarketChunkFile(l.workerID, l.chunkID)
	}
	return nil
}

func removeMarketChunkFile(workerID, chunkID string) {
	for _, root := range []string{marketStorageRoot(), marketDataRoot()} {
		p := filepathJoinMarket(root, workerID, chunkID+".dat")
		if p == "" {
			continue
		}
		safe, ok := pathsafe.Allow(p)
		if !ok || !pathsafe.AbsRE.MatchString(safe) {
			continue
		}
		_ = os.Remove(safe)
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
