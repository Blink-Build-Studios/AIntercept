package interceptor

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Blink-Build-Studios/aintercept/aintercept/internal/identity"
)

// A call held for its identity keeps its callbacks' order when the hold ends
// while the stream is queuing its next one (#153): the reply that arrives as
// the held start and request are released is queued after them, never
// between. The callback is queued from inside the release, after the start
// and before the request, which is where the order once inverted: the
// release had stopped counting the call held before queuing what it held,
// so a callback queued then skipped the hold and went first.
func TestHeldCallKeepsItsOrderAtRelease(t *testing.T) {
	release := make(chan struct{})
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.WriteHeader(http.StatusForbidden)
	}))
	defer p.Close()
	ids := identity.New(identity.Config{Lookup: true, Origin: p.URL, Client: p.Client()})
	defer ids.Close()
	c := &Client{cfg: Config{QueueSize: 1024}, queues: []chan job{make(chan job, 64)},
		held: map[string][]job{}, idents: map[string]*callIdentity{}, verdicts: map[string]*callVerdicts{},
		now: time.Now}

	var mu sync.Mutex
	var order []string
	queued := make(chan struct{}) // the reply's enqueue has returned
	c.pushed = func(j job) {
		mu.Lock()
		order = append(order, kindOf(j))
		mu.Unlock()
		if j.start == nil {
			return
		}
		// The stream queues the reply now, while the release is under way.
		// Correct code holds it until the release is done (it can't finish
		// here); the bug queued it at once.
		go func() {
			c.enqueue(job{callID: "held", reply: &replyJob{}})
			close(queued)
		}()
		select {
		case <-queued:
		case <-time.After(200 * time.Millisecond):
		}
	}

	lk := ids.Begin("kh", "", "api.anthropic.com", map[string]string{"authorization": "Bearer sk-ant-oat01-X"})
	c.ObserveCall(&CallInfo{CallID: "held", Host: "api.anthropic.com", KeyHash: "kh", Identities: ids, Lookup: lk}, 5*time.Second)
	c.enqueue(job{callID: "held", req: &Request{}})
	close(release) // the lookup answers: the hold ends
	c.awaiting.Wait()
	<-queued

	mu.Lock()
	defer mu.Unlock()
	if want := []string{"start", "request", "reply"}; !slices.Equal(order, want) {
		t.Fatalf("queued %v, want %v: a callback went between the held ones", order, want)
	}
}

func kindOf(j job) string {
	switch {
	case j.start != nil:
		return "start"
	case j.turn != nil:
		return "turn"
	case j.req != nil:
		return "request"
	case j.reply != nil:
		return "reply"
	}
	return "complete"
}
