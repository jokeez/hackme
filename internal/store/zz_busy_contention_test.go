package store_test

// SQLiteDSN's busy timeout is load-bearing and invisible: a caller that opens a
// bare path gets no timeout at all and dies on the first write collision instead
// of waiting. That is not theoretical - it took out a coordinator budget test in
// CI, where the async pool_pay_day writer logged
//
//   pool_pay_day persist: database is locked (5) (SQLITE_BUSY)
//
// and the lost write made the reload read zeros. The same test passes 25 runs in
// a row on an idle machine, which is why the DSN's contract is worth pinning
// rather than trusting.

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"hackme/internal/store"
)

// writeUnderContention holds a write transaction on one connection for 400ms and
// writes from a second one, returning what the second writer saw.
func writeUnderContention(t *testing.T, dsnFor func(string) string) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "contention.db")
	a, err := sql.Open("sqlite", dsnFor(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	if _, err := a.Exec(`CREATE TABLE t(k INTEGER PRIMARY KEY, v INTEGER)`); err != nil {
		t.Fatal(err)
	}
	b, err := sql.Open("sqlite", dsnFor(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })

	tx, err := a.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO t(k,v) VALUES(1,1)`); err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() {
		time.Sleep(400 * time.Millisecond)
		_ = tx.Commit()
		close(released)
	}()
	_, werr := b.Exec(`INSERT INTO t(k,v) VALUES(2,2)`)
	<-released
	return werr
}

func TestSQLiteDSNWaitsOutAWriteLock(t *testing.T) {
	if err := writeUnderContention(t, store.SQLiteDSN); err != nil {
		t.Fatalf("store.SQLiteDSN lost a write to contention: %v — busy_timeout missing from the DSN?", err)
	}
}

// The other half of the contract: a bare path really does fail, so the test above
// is proving something. Skipped rather than failed if the platform does not
// reproduce the collision - the point is the DSN, not this.
func TestBarePathHasNoBusyTimeout(t *testing.T) {
	err := writeUnderContention(t, func(p string) string { return p })
	if err == nil {
		t.Skip("no write collision observed here; nothing proven either way")
	}
	t.Logf("bare path under contention: %v", err)
}
