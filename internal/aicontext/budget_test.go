package aicontext

import (
	"math"
	"testing"
)

func TestBudgetAccountsForAllPartsAndRejectsOverflow(t *testing.T) {
	b := Budget{Window: 8192, System: 1024, Input: 4096, Output: 2048, Reserve: 1024}
	if !b.Fits() || b.RemainingInput() != 4096 {
		t.Fatal(b)
	}
	b.Input++
	if b.Fits() {
		t.Fatal("oversized request fit")
	}
	b.Input = math.MaxInt
	if b.Fits() {
		t.Fatal("overflow accepted")
	}
	b.Input = -1
	if b.Fits() {
		t.Fatal("negative count accepted")
	}
}
