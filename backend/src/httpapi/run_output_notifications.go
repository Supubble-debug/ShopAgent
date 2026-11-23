package httpapi

import "sync"

// A process-local wake-up hint. Durable events, cursors and recovery stay in
// MySQL; no answer data or channel remains after its last subscriber leaves.
type runOutputNotifications struct {
	mu          sync.Mutex
	subscribers map[string]map[chan struct{}]struct{}
}

func (n *runOutputNotifications) subscribe(runID string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	n.mu.Lock()
	if n.subscribers == nil {
		n.subscribers = make(map[string]map[chan struct{}]struct{})
	}
	if n.subscribers[runID] == nil {
		n.subscribers[runID] = make(map[chan struct{}]struct{})
	}
	n.subscribers[runID][ch] = struct{}{}
	n.mu.Unlock()
	return ch, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		delete(n.subscribers[runID], ch)
		if len(n.subscribers[runID]) == 0 {
			delete(n.subscribers, runID)
		}
	}
}

func (n *runOutputNotifications) publish(runID string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for ch := range n.subscribers[runID] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}
