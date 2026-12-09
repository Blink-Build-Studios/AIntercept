package membudget

import (
	"sync"
	"testing"
)

func TestBudgetCountsConcurrentChargesAndPeak(t *testing.T) {
	b := New(1000)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.Add(10)
			b.Add(-10)
		}()
	}
	wg.Wait()
	if b.Held() != 0 || b.Peak() < 10 || b.Peak() > 500 {
		t.Fatalf("held %d peak %d", b.Held(), b.Peak())
	}
	b.Add(500)
	if u := b.Utilization(); u != 0.5 {
		t.Fatalf("utilization %v", u)
	}
	var nilBudget *Budget
	nilBudget.Add(5) // no panic
	if nilBudget.Utilization() != 0 {
		t.Fatal("nil budget")
	}
}

// TryAdd charges only what fits under the limit, so a caller that can do
// without the bytes (a decode that can stop early) never pushes the budget
// past it. A nil budget admits everything.
func TestTryAddRefusesPastTheLimit(t *testing.T) {
	b := New(100)
	if !b.TryAdd(60) || b.Held() != 60 {
		t.Fatalf("60 of 100: held %d", b.Held())
	}
	if b.TryAdd(41) || b.Held() != 60 {
		t.Fatalf("41 more would pass the limit: held %d", b.Held())
	}
	if !b.TryAdd(40) || b.Held() != 100 || b.Peak() != 100 {
		t.Fatalf("exactly to the limit: held %d peak %d", b.Held(), b.Peak())
	}
	b.Add(50) // what can't be refused still counts
	if b.TryAdd(1) {
		t.Fatal("over the limit: nothing more fits")
	}
	var nilBudget *Budget
	if !nilBudget.TryAdd(1 << 40) {
		t.Fatal("a nil budget refuses nothing")
	}
}
