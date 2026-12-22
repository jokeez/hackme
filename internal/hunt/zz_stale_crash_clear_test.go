package hunt

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResetHuntSessionCrashDirWipesPriorArtifacts(t *testing.T) {
	corpus := t.TempDir()
	crashDir := filepath.Join(corpus, ".hunt-run", "crashes")
	if err := os.MkdirAll(crashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(crashDir, "crash-stale")
	body := []byte("old-crash")
	if err := os.WriteFile(stale, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NoteUploadedCrashBytes(corpus, [][]byte{body}); err != nil {
		t.Fatal(err)
	}
	if err := resetHuntSessionCrashDir(corpus, crashDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale crash must be gone, err=%v", err)
	}
	// Dir must exist again for libFuzzer artifact_prefix.
	if st, err := os.Stat(crashDir); err != nil || !st.IsDir() {
		t.Fatalf("crash dir must be recreated: %v", err)
	}
	if got := collectCrashArtifacts(corpus, filepath.Join(corpus, ".hunt-run"), 16); len(got) != 0 {
		t.Fatalf("collector must see empty crash dir, got %v", got)
	}
}

func TestResetHuntSessionCrashDirKeepsUnuploaded(t *testing.T) {
	if crashResetDeletes(false) {
		t.Fatal("an unuploaded crash must stay")
	}
	if !crashResetDeletes(true) {
		t.Fatal("an uploaded crash must be cleared")
	}
	corpus := t.TempDir()
	crashDir := filepath.Join(corpus, ".hunt-run", "crashes")
	if err := os.MkdirAll(crashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sent := []byte("already-sent")
	kept := []byte("not-sent-yet")
	if err := os.WriteFile(filepath.Join(crashDir, "crash-sent"), sent, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(crashDir, "crash-keep"), kept, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NoteUploadedCrashBytes(corpus, [][]byte{sent}); err != nil {
		t.Fatal(err)
	}
	if err := resetHuntSessionCrashDir(corpus, crashDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(crashDir, "crash-sent")); !os.IsNotExist(err) {
		t.Fatalf("uploaded crash still present: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(crashDir, "crash-keep"))
	if err != nil || string(got) != string(kept) {
		t.Fatalf("unuploaded crash = %q err=%v", got, err)
	}
}

func TestResetHuntSessionCrashDirRejectsEscape(t *testing.T) {
	corpus := t.TempDir()
	outside := filepath.Join(t.TempDir(), "crashes")
	if err := resetHuntSessionCrashDir(corpus, outside); err == nil {
		t.Fatal("escape path must fail")
	}
}

func TestUploadedCrashMarkerStaysOutsideCorpus(t *testing.T) {
	corpus := t.TempDir()
	body := []byte("sent-crash")
	if err := NoteUploadedCrashBytes(corpus, [][]byte{body}); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(corpus, ".hunt-run", "uploaded-crash-hashes")
	if _, err := os.Stat(inside); !os.IsNotExist(err) {
		t.Fatal("receipt was written inside the corpus bind")
	}
	marker := uploadedCrashMarkerPath(corpus)
	if filepath.Dir(marker) == corpus || strings.HasPrefix(marker, corpus+string(os.PathSeparator)) {
		t.Fatalf("marker still under corpus: %s", marker)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal(err)
	}
	// A harness-writable file under the old name must not authorize deletion.
	if err := os.MkdirAll(filepath.Join(corpus, ".hunt-run"), 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("forged"))
	if err := os.WriteFile(inside, []byte(hex.EncodeToString(sum[:])+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := UploadedCrashHashes(corpus)[hex.EncodeToString(sum[:])]; ok {
		t.Fatal("forged in-corpus receipt was trusted")
	}
}

func TestLegacyUploadedCrashReceiptIsNotTrusted(t *testing.T) {
	corpus := t.TempDir()
	crashDir := filepath.Join(corpus, ".hunt-run", "crashes")
	if err := os.MkdirAll(crashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte("legacy-sent")
	if err := os.WriteFile(filepath.Join(crashDir, "crash-legacy"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	hexSum := hex.EncodeToString(sum[:])
	legacy := filepath.Join(corpus, ".hunt-run", "uploaded-crash-hashes")
	if err := os.WriteFile(legacy, []byte(hexSum+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := loadUploadedCrashHashes(corpus)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[hexSum]; ok {
		t.Fatal("legacy in-corpus receipt was trusted")
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatal("legacy receipt stayed inside the corpus")
	}
	if err := resetHuntSessionCrashDir(corpus, crashDir); err != nil {
		t.Fatal(err)
	}
	kept, err := os.ReadFile(filepath.Join(crashDir, "crash-legacy"))
	if err != nil || string(kept) != string(body) {
		t.Fatalf("legacy receipt deleted an untrusted crash: %q err=%v", kept, err)
	}
}

func TestResetHuntSessionCrashDirReloadsEmptyReceipt(t *testing.T) {
	corpus := t.TempDir()
	crashDir := filepath.Join(corpus, ".hunt-run", "crashes")
	if err := os.MkdirAll(crashDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := []byte("last-sent")
	if err := os.WriteFile(filepath.Join(crashDir, "crash-last"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NoteUploadedCrashBytes(corpus, [][]byte{body}); err != nil {
		t.Fatal(err)
	}
	if err := resetHuntSessionCrashDir(corpus, crashDir); err != nil {
		t.Fatal(err)
	}
	marker := uploadedCrashMarkerPath(corpus)
	st, err := os.Stat(marker)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() != 0 {
		t.Fatalf("cleared receipt size=%d", st.Size())
	}
	if err := resetHuntSessionCrashDir(corpus, crashDir); err != nil {
		t.Fatalf("second reset after empty receipt: %v", err)
	}
	if _, err := loadUploadedCrashHashes(corpus); err != nil {
		t.Fatalf("empty receipt must load: %v", err)
	}
}

func TestResetHuntSessionCrashDirCreatesMissingSession(t *testing.T) {
	corpus := t.TempDir()
	crashDir := filepath.Join(corpus, ".hunt-run", "crashes")
	// Fresh corpus: neither .hunt-run nor crashes exist yet (was soft-skipping).
	if err := resetHuntSessionCrashDir(corpus, crashDir); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(crashDir); err != nil || !st.IsDir() {
		t.Fatalf("crash dir must exist: %v", err)
	}
}
