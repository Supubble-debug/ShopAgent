package httpapi

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func TestRunOutputNotificationsFanOutCoalesceAndUnsubscribe(t *testing.T) {
	var notifications runOutputNotifications
	first, leaveFirst := notifications.subscribe("a")
	second, leaveSecond := notifications.subscribe("a")
	other, leaveOther := notifications.subscribe("b")
	defer leaveOther()
	notifications.publish("a")
	notifications.publish("a")
	for _, ch := range []<-chan struct{}{first, second} {
		select {
		case <-ch:
		default:
			t.Fatal("subscriber missed publication")
		}
		select {
		case <-ch:
			t.Fatal("notifications did not coalesce")
		default:
		}
	}
	select {
	case <-other:
		t.Fatal("notification crossed run identity")
	default:
	}
	leaveFirst()
	leaveFirst()
	notifications.publish("a")
	select {
	case <-first:
		t.Fatal("departed subscriber was notified")
	default:
	}
	select {
	case <-second:
	default:
		t.Fatal("remaining subscriber missed publication")
	}
	leaveSecond()
	leaveOther()
	if len(notifications.subscribers) != 0 {
		t.Fatal("subscriber registry leaked completed runs")
	}
}

func TestRunOutputNotificationsConcurrentLifecycle(t *testing.T) {
	var notifications runOutputNotifications
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_, leave := notifications.subscribe("run")
				notifications.publish("run")
				leave()
			}
		}()
	}
	wg.Wait()
	if len(notifications.subscribers) != 0 {
		t.Fatal("concurrent subscriber lifecycle leaked state")
	}
}

type notificationOutputStore struct {
	store.Store
	mu      sync.Mutex
	out     domain.RunOutput
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *notificationOutputStore) ReadRunOutput(context.Context, string, string, int64) (domain.RunOutput, error) {
	s.mu.Lock()
	out := s.out
	s.mu.Unlock()
	s.once.Do(func() { close(s.started); <-s.release })
	return out, nil
}

func TestRunOutputSubscriptionRetainsWakeBetweenReplayAndWait(t *testing.T) {
	st := &notificationOutputStore{
		out:     domain.RunOutput{Enabled: true, Snapshot: domain.AgentRun{RunID: "run", Status: domain.RunStatusRunning}},
		started: make(chan struct{}), release: make(chan struct{}),
	}
	s := &Server{store: st}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	response := httptest.NewRecorder()
	request := httptest.NewRequest("GET", "/events", nil).WithContext(ctx)
	done := make(chan struct{})
	go func() { defer close(done); s.subscribeRunOutput(response, request, "account", "run", 0) }()
	select {
	case <-st.started:
	case <-time.After(time.Second):
		t.Fatal("initial read did not start")
	}
	st.mu.Lock()
	st.out = domain.RunOutput{Enabled: true, LastSeq: 1,
		Snapshot: domain.AgentRun{RunID: "run", Status: domain.RunStatusCompleted},
		Events:   []domain.SSEEvent{{Type: "message_end", RunID: "run", Seq: 1}},
	}
	st.mu.Unlock()
	// Commit while the first read still holds its old snapshot. The wake must
	// survive until the subscription moves from replay into its select loop.
	s.outputNotifications.publish("run")
	close(st.release)
	select {
	case <-done:
	case <-time.After(750 * time.Millisecond):
		t.Fatal("local commit waited for the one-second database fallback")
	}
	if !strings.Contains(response.Body.String(), "event: message_end") {
		t.Fatal(response.Body.String())
	}
	if len(s.outputNotifications.subscribers) != 0 {
		t.Fatal("finished subscription leaked its notifier")
	}
}
