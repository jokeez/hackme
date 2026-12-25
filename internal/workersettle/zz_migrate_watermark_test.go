package workersettle

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestMigrateFromJSONDoesNotRollBackWatermarks(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SetSettledSUP(ctx, "w1", 100, "HMC-0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`UPDATE settle_workers SET settled_hmc=50, settled_units=? WHERE worker_id=?`, HMCToUnits(50), "w1"); err != nil {
		t.Fatal(err)
	}
	jp := filepath.Join(dir, "state.json")
	raw := []byte(`{"workers":{"w1":{"settled_hmc":5,"settled_sup":10,"payout_address":"HMC-0123456789abcdef"}},"meta":{}}`)
	if err := os.WriteFile(jp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ok, err := st.MigrateFromJSON(ctx, jp)
	if err != nil || !ok {
		t.Fatalf("migrate ok=%v err=%v", ok, err)
	}
	row, err := st.GetWorker(ctx, "w1")
	if err != nil {
		t.Fatal(err)
	}
	if row.SettledSUP != 100 || row.SettledSUPUnits != HMCToUnits(100) {
		t.Fatalf("SUP watermark rolled back to %v units=%d", row.SettledSUP, row.SettledSUPUnits)
	}
	if row.SettledHMC != 50 || row.SettledUnits != HMCToUnits(50) {
		t.Fatalf("HMC watermark rolled back to %v units=%d", row.SettledHMC, row.SettledUnits)
	}
	d := ComputeAccrualDelta(HMCToUnits(100), row.SettledSUPUnits, 0)
	if d.DeltaUnits != 0 {
		t.Fatalf("rolled-back watermark would repay %d", d.DeltaUnits)
	}
}
