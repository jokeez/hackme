package hunt

import (
	"fmt"
	"testing"
)

func TestWriteRegressionSeedCorpusAcceptsDeliverableCap(t *testing.T) {
	dir := t.TempDir()
	units := make([][]byte, 0, 65)
	for i := 0; i < 65; i++ {
		units = append(units, []byte(fmt.Sprintf("seed-%d", i)))
	}
	if _, err := WriteRegressionSeedCorpus(dir, "cap-65", units); err != nil {
		t.Fatalf("65 unique inputs must freeze under the deliverable cap: %v", err)
	}
	over := make([][]byte, 0, DeliverableMaxCorpus+1)
	for i := 0; i < DeliverableMaxCorpus+1; i++ {
		over = append(over, []byte(fmt.Sprintf("over-%d", i)))
	}
	if _, err := WriteRegressionSeedCorpus(dir, "cap-over", over); err == nil {
		t.Fatal("corpus above the deliverable cap must fail closed")
	}
}
