package events

import (
	"io"
	"sync/atomic"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/membudget"
)

// The decode budget: in the observer, the memory budget its streams' buffers
// are charged to (SetDecodeBudget). A compressed body's decoded bytes are
// charged to it as they're produced, and decoding stops where the budget has
// no room: a small body that inflates (up to maxDecodedBody) can't take the
// observer past its budget. A body cut there reads as a truncated one (no
// tools or model from a cut JSON body), and the cut is counted (DecodeStats).
// Without a budget (the worker, tools) nothing is charged.
var (
	decodeBudget  atomic.Pointer[membudget.Budget]
	decodeRefused atomic.Uint64
)

// SetDecodeBudget makes b the budget decoded bodies are charged to (nil:
// none).
func SetDecodeBudget(b *membudget.Budget) { decodeBudget.Store(b) }

// DecodeStats counts decodes the budget cut short.
type DecodeStats struct {
	// Refused is how many decodes stopped because the memory budget had no
	// room for more of the decoded body.
	Refused uint64 `json:"refused"`
}

// DecodeStatsNow is a snapshot of the decode counters.
func DecodeStatsNow() DecodeStats { return DecodeStats{Refused: decodeRefused.Load()} }

// releaseDecoded returns n charged bytes to the decode budget.
func releaseDecoded(n int64) {
	if n != 0 {
		decodeBudget.Load().Add(-n)
	}
}

// decodeGrowth is the first buffer a decode reads into; it doubles from there.
const decodeGrowth = 32 << 10

// readDecoded reads r (already limited to maxDecodedBody) to its end,
// growing its buffer only by what the decode budget admits. It returns what
// was read, whether the budget cut it short, and the bytes it charged (the
// buffer's capacity), which the caller releases when it drops the buffer.
func readDecoded(r io.Reader) (out []byte, cut bool, charged int64, err error) {
	b := decodeBudget.Load()
	for {
		if len(out) == cap(out) {
			if cap(out) >= maxDecodedBody {
				return out, false, charged, nil // the decode cap: the rest is never read
			}
			grow := min(max(2*cap(out), decodeGrowth), maxDecodedBody)
			if !b.TryAdd(int64(grow - cap(out))) {
				decodeRefused.Add(1)
				return out, true, charged, nil
			}
			if b != nil {
				charged += int64(grow - cap(out))
			}
			grown := make([]byte, len(out), grow)
			copy(grown, out)
			out = grown
		}
		n, rerr := r.Read(out[len(out):cap(out)])
		out = out[:len(out)+n]
		if rerr == io.EOF {
			return out, false, charged, nil
		}
		if rerr != nil {
			return out, false, charged, rerr
		}
	}
}
