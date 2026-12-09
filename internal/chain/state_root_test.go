package chain

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"testing"
)

func TestHashStateRootIndependentOfInputOrder(t *testing.T) {
	a := AccountState{Address: "HMC-b", BalanceUnits: 2, NextNonce: 9}
	b := AccountState{Address: "HMC-a", BalanceUnits: 1, BalanceSUPUnits: 3, HMSNextNonce: 4}
	c := StateCounters{MintedUnits: 100, BurnedUnits: 7, OrderEscrowUnits: 5}
	left, err := HashStateRoot([]AccountState{a, b}, c)
	if err != nil {
		t.Fatal(err)
	}
	right, err := HashStateRoot([]AccountState{b, a}, c)
	if err != nil {
		t.Fatal(err)
	}
	if left != right {
		t.Fatalf("order changed the root: %s vs %s", left, right)
	}
	if len(left) != 64 {
		t.Fatalf("root %q", left)
	}
}

func TestHashStateRootEncoding(t *testing.T) {
	accounts := []AccountState{{
		Address:         "HMC-a",
		BalanceUnits:    1,
		BalanceSUPUnits: 2,
		BalanceHMSUnits: 3,
		NextNonce:       4,
		SUPNextNonce:    5,
		HMSNextNonce:    6,
	}}
	c := StateCounters{
		MintedUnits: 10, BurnedUnits: 11, OrderEscrowUnits: 12, HMSMarketEscrowUnits: 13,
		SUPMintedUnits: 14, SUPBurnedUnits: 15, HMSMintedUnits: 16, HMSBurnedUnits: 17,
	}
	got, err := HashStateRoot(accounts, c)
	if err != nil {
		t.Fatal(err)
	}
	buf := append([]byte(stateRootDomain), 0, 0, 0, 1)
	var u16 [2]byte
	binary.BigEndian.PutUint16(u16[:], uint16(len("HMC-a")))
	buf = append(buf, u16[:]...)
	buf = append(buf, "HMC-a"...)
	for _, v := range []uint64{1, 2, 3, 4, 5, 6, 10, 11, 12, 13, 14, 15, 16, 17} {
		buf = appendU64(buf, v)
	}
	sum := sha256.Sum256(buf)
	want := hex.EncodeToString(sum[:])
	if got != want {
		t.Fatalf("encoding drifted: got %s want %s", got, want)
	}
	changed := c
	changed.BurnedUnits = 99
	other, err := HashStateRoot(accounts, changed)
	if err != nil {
		t.Fatal(err)
	}
	if other == got {
		t.Fatal("burn counter did not change the root")
	}
}
