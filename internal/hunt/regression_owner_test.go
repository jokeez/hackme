package hunt

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadRegressionOwnerFailClosedUnlessAllowlisted(t *testing.T) {
	data := t.TempDir()
	store, err := RegressionStoreDir(data)
	if err != nil {
		t.Fatal(err)
	}
	cust := filepath.Join(store, "cust-unowned")
	if err := os.MkdirAll(cust, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRegressionOwner(data, "cust-unowned"); err == nil {
		t.Fatal("missing owner.json on a customer freeze must fail closed")
	}

	smoke := filepath.Join(store, "ci-hunt-smoke-lua-pay")
	if err := os.MkdirAll(smoke, 0o755); err != nil {
		t.Fatal(err)
	}
	owner, err := LoadRegressionOwner(data, "ci-hunt-smoke-lua-pay")
	if err != nil || owner != nil {
		t.Fatalf("allowlisted smoke baseline: owner=%v err=%v", owner, err)
	}

	op := filepath.Join(store, "regress-new")
	if err := os.MkdirAll(op, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := SaveRegressionOperator(data, "regress-new"); err != nil {
		t.Fatal(err)
	}
	owner, err = LoadRegressionOwner(data, "regress-new")
	if err != nil || owner != nil {
		t.Fatalf("operator-bound freeze: owner=%v err=%v", owner, err)
	}
}
