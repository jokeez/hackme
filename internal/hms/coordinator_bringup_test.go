package hms

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUnsealedEpochRollsAfterSealWindow(t *testing.T) {
	dir := t.TempDir()
	db, err := OpenDB(filepath.Join(dir, "hms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := Config{
		MinQuotaGB: 10, MaxQuotaGB: 1000,
		EpochDuration: 120 * time.Second, FreezeAfter: 90 * time.Second, SealWindow: 60 * time.Second,
		InitialSealTarget: defaultSealTarget(),
	}
	coord := NewCoordinator(db, cfg)
	now := time.Now().Unix()
	var root [32]byte
	root[0] = 7
	if _, err := db.Exec(`INSERT INTO hms_epochs(epoch_id, started_unix, freeze_unix, seal_end_unix, manifest_root, seal_target, sealed, payouts_enabled)
		VALUES(1,?,?,?,?,?,0,0)`, now-400, now-310, now-220, root[:], defaultSealTarget()); err != nil {
		t.Fatal(err)
	}
	if err := coord.tickEpoch(); err != nil {
		t.Fatal(err)
	}
	ep, err := coord.CurrentEpoch()
	if err != nil {
		t.Fatal(err)
	}
	if ep.EpochID != 2 {
		t.Fatalf("unsealed epoch stayed at %d after the seal window", ep.EpochID)
	}
	var payouts int
	if err := db.QueryRow(`SELECT payouts_enabled FROM hms_epochs WHERE epoch_id=1`).Scan(&payouts); err != nil {
		t.Fatal(err)
	}
	if payouts != 0 {
		t.Fatalf("missed seal opened payouts: %d", payouts)
	}
}

func TestIssueChallengeWithoutChunkFileIsNotNull(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HMS_MARKET_DATA_DIR", filepath.Join(dir, "market"))
	t.Setenv("HMS_MARKET_STORAGE_ROOT", filepath.Join(dir, "storage"))
	db, err := OpenDB(filepath.Join(dir, "hms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	coord := NewCoordinator(db, Config{
		MinQuotaGB: 10, MaxQuotaGB: 1000,
		EpochDuration: time.Hour, FreezeAfter: 50 * time.Minute, SealWindow: 10 * time.Minute,
		InitialSealTarget: defaultSealTarget(),
	})
	if err := coord.RegisterStorageWorker("w1", repeatHex(64), 100); err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte{9}, 128)
	sum := sha256.Sum256(data)
	if err := coord.AssignChunk("chunk-missing", "w1", sum[:], uint64(len(data)), nil); err != nil {
		t.Fatal(err)
	}
	ch, err := coord.IssueChallenge("w1")
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM hms_challenges WHERE challenge_id=? AND sector_proof_expected IS NOT NULL`, ch["challenge_id"]).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("challenge insert stored NULL sector_proof_expected")
	}
}

func TestIssueChallengeReadsLocalWorkerDir(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("HMS_MARKET_DATA_DIR", filepath.Join(dir, "market"))
	t.Setenv("HMS_MARKET_STORAGE_ROOT", filepath.Join(dir, "storage"))
	db, err := OpenDB(filepath.Join(dir, "hms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	coord := NewCoordinator(db, Config{
		MinQuotaGB: 10, MaxQuotaGB: 1000,
		EpochDuration: time.Hour, FreezeAfter: 50 * time.Minute, SealWindow: 10 * time.Minute,
		InitialSealTarget: defaultSealTarget(),
	})
	if err := coord.RegisterStorageWorker("w1", repeatHex(64), 100); err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte{4}, 256)
	sum := sha256.Sum256(data)
	if err := coord.AssignChunk("chunk-local", "w1", sum[:], uint64(len(data)), nil); err != nil {
		t.Fatal(err)
	}
	workerDir := filepath.Join(dir, "data", "hms-storage", "w1")
	if err := os.MkdirAll(workerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workerDir, "chunk-local.dat"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	ch, err := coord.IssueChallenge("w1")
	if err != nil {
		t.Fatal(err)
	}
	var expected []byte
	if err := db.QueryRow(`SELECT sector_proof_expected FROM hms_challenges WHERE challenge_id=?`, ch["challenge_id"]).Scan(&expected); err != nil {
		t.Fatal(err)
	}
	if len(expected) != 32 {
		t.Fatalf("expected sector proof len=%d", len(expected))
	}
}

func TestStoreAssignedChunkMakesProofVerifiable(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HMS_MARKET_DATA_DIR", filepath.Join(dir, "market"))
	t.Setenv("HMS_MARKET_STORAGE_ROOT", filepath.Join(dir, "storage"))
	db, err := OpenDB(filepath.Join(dir, "hms.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	coord := NewCoordinator(db, Config{
		MinQuotaGB: 10, MaxQuotaGB: 1000,
		EpochDuration: time.Hour, FreezeAfter: 50 * time.Minute, SealWindow: 10 * time.Minute,
		InitialSealTarget: defaultSealTarget(),
	})
	if err := coord.RegisterStorageWorker("w1", repeatHex(64), 100); err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte{5}, 192)
	sum := sha256.Sum256(data)
	if err := coord.AssignChunk("chunk-up", "w1", sum[:], uint64(len(data)), nil); err != nil {
		t.Fatal(err)
	}
	if err := coord.StoreAssignedChunk("w1", "chunk-up", data); err != nil {
		t.Fatal(err)
	}
	ch, err := coord.IssueChallenge("w1")
	if err != nil {
		t.Fatal(err)
	}
	offset := uint64FromAny(ch["sector_offset"])
	want := SectorProofFromCiphertext(data, offset)
	var expected []byte
	if err := db.QueryRow(`SELECT sector_proof_expected FROM hms_challenges WHERE challenge_id=?`, ch["challenge_id"]).Scan(&expected); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(expected, want[:]) {
		t.Fatal("stored sector proof does not match uploaded ciphertext")
	}
}
