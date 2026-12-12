package events

import "sync"

type Change struct {
	Kind  string `json:"kind"`
	ID    string `json:"id,omitempty"`
	JobID string `json:"-"`
}
type Bus struct {
	mu          sync.Mutex
	subscribers map[chan Change]struct{}
}

func (b *Bus) Subscribe() (<-chan Change, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.subscribers == nil {
		b.subscribers = map[chan Change]struct{}{}
	}
	ch := make(chan Change, 16)
	b.subscribers[ch] = struct{}{}
	return ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if _, ok := b.subscribers[ch]; ok {
			delete(b.subscribers, ch)
			close(ch)
		}
	}
}
func (b *Bus) Publish(change Change) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subscribers {
		select {
		case ch <- change:
		default:
			// A slow subscriber needs a full refresh, not a silently stale view.
		drain:
			for {
				select {
				case <-ch:
				default:
					break drain
				}
			}
			ch <- Change{Kind: "resync"}
		}
	}
}
