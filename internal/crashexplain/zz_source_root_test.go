package crashexplain

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveRejectsPathOutsideSourceRoot(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "operator.env")
	if err := os.WriteFile(outside, []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := resolve(outside, root); got != "" {
		t.Fatalf("absolute outside path resolved to %q", got)
	}
	if got := resolve("../"+filepath.Base(filepath.Dir(outside))+"/operator.env", root); got != "" {
		t.Fatalf("relative escape resolved to %q", got)
	}
	inside := filepath.Join(root, "src.c")
	if err := os.WriteFile(inside, []byte("int x;\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := resolve("src.c", root); got == "" {
		t.Fatal("path inside source root was refused")
	}
}
