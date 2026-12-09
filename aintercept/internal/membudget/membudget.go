// Package membudget measures the bytes the observer holds for traffic in
// flight: request/response bodies buffered per stream, WebSocket decoder
// state and turns in progress, and bodies queued for extraction. The observer
// reports held, peak and utilization (held / limit) on /stats, for sizing its
// memory limit. Buffering traffic never waits on it or is refused by it (Add);
// work that can stop early asks first (TryAdd): decoding a compressed body
// stops at the budget, so a small body that inflates can't take the observer
// past it. No load balancer or autoscaler reads it.
package membudget

import "sync/atomic"

// Budget is a byte budget shared by all streams of one observer.
type Budget struct {
	limit int64
	held  atomic.Int64
	peak  atomic.Int64
}

// New returns a budget of limit bytes (at least 1).
func New(limit int64) *Budget {
	return &Budget{limit: max(limit, 1)}
}

// Add charges n bytes, or releases them when n is negative. A nil Budget
// ignores it, so callers need no checks.
func (b *Budget) Add(n int64) {
	if b == nil || n == 0 {
		return
	}
	b.notePeak(b.held.Add(n))
}

// notePeak raises the peak to v if it's higher.
func (b *Budget) notePeak(v int64) {
	for {
		p := b.peak.Load()
		if v <= p || b.peak.CompareAndSwap(p, v) {
			return
		}
	}
}

// Held is the bytes currently held.
func (b *Budget) Held() int64 {
	if b == nil {
		return 0
	}
	return b.held.Load()
}

// Limit is the budget's size in bytes.
func (b *Budget) Limit() int64 {
	if b == nil {
		return 0
	}
	return b.limit
}

// Peak is the most bytes held at once since start.
func (b *Budget) Peak() int64 {
	if b == nil {
		return 0
	}
	return b.peak.Load()
}

// Utilization is held / limit (may exceed 1).
func (b *Budget) Utilization() float64 {
	if b == nil {
		return 0
	}
	return float64(b.held.Load()) / float64(b.limit)
}

// TryAdd charges n bytes only if they fit under the limit, and reports
// whether it did. A caller that can do without the bytes (a decode that can
// stop early) uses it, so it never takes the budget past its limit. A nil
// Budget admits everything.
func (b *Budget) TryAdd(n int64) bool {
	if b == nil || n <= 0 {
		return true
	}
	for {
		h := b.held.Load()
		if h+n > b.limit {
			return false
		}
		if b.held.CompareAndSwap(h, h+n) {
			b.notePeak(h + n)
			return true
		}
	}
}
