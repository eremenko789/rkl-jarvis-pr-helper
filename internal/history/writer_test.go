package history

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
)

type fakeStore struct {
	mu      sync.Mutex
	events  []string
	err     error
	delay   time.Duration
	blockCh chan struct{}
}

func (f *fakeStore) record(event string) error {
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	if f.blockCh != nil {
		<-f.blockCh
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, event)
	return f.err
}

func (f *fakeStore) eventsList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.events...)
}

func (f *fakeStore) InsertDelivery(_ context.Context, d Delivery) error {
	return f.record("insert_delivery:" + d.ID)
}

func (f *fakeStore) UpdateDeliveryOutcome(_ context.Context, id string, _ int, outcome, _ string) error {
	return f.record("update_outcome:" + id + ":" + outcome)
}

func (f *fakeStore) CompleteDelivery(_ context.Context, id, status, _ string, _ int64, _ time.Time) error {
	return f.record("complete_delivery:" + id + ":" + status)
}

func (f *fakeStore) InsertCheckResult(_ context.Context, r CheckResult) error {
	return f.record("check_result:" + r.DeliveryID + ":" + r.Name)
}

func (f *fakeStore) InsertTriggerResult(_ context.Context, r TriggerResult) error {
	return f.record("trigger_result:" + r.DeliveryID + ":" + r.Name)
}

type fakeMetrics struct {
	mu     sync.Mutex
	counts map[string]int
}

func (f *fakeMetrics) RecordHistoryWrite(stage, result string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.counts == nil {
		f.counts = map[string]int{}
	}
	f.counts[stage+"/"+result]++
}

func (f *fakeMetrics) get(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[key]
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestWriterFIFOAndMetrics(t *testing.T) {
	store := &fakeStore{}
	fm := &fakeMetrics{}
	w := NewWriter(store, []string{"secret"}, testLogger())
	w.metrics = fm
	w.Start()

	if !w.SubmitDelivery(Delivery{ID: "id-1", Outcome: OutcomeAccepted, HTTPStatus: 202, RequestHeaders: map[string]string{"Authorization": "secret"}, RequestBody: "secret"}) {
		t.Fatal("delivery submit should be accepted")
	}
	if !w.SubmitProcessing("id-1", ProcessingProcessed, "", 15*time.Millisecond, time.Now(), []CheckResult{{DeliveryID: "id-1", Name: "c1", Outcome: ResultSuccess}}, []TriggerResult{{DeliveryID: "id-1", Name: "t1", Outcome: ResultSuccess}}) {
		t.Fatal("processing submit should be accepted")
	}
	w.Stop(time.Second)

	want := []string{"insert_delivery:id-1", "complete_delivery:id-1:processed", "check_result:id-1:c1", "trigger_result:id-1:t1"}
	got := store.eventsList()
	if len(got) != len(want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if fm.get("webhook/recorded") != 1 || fm.get("processing/recorded") != 1 {
		t.Fatalf("unexpected metrics: %+v", fm.counts)
	}
}

func TestWriterDropsWhenQueueFull(t *testing.T) {
	store := &fakeStore{}
	fm := &fakeMetrics{}
	w := NewWriter(store, nil, testLogger())
	w.metrics = fm
	// Writer not started: first defaultWriterQueueSize submissions fill the queue.
	for i := 0; i < defaultWriterQueueSize; i++ {
		if !w.SubmitDelivery(Delivery{ID: "id", Outcome: OutcomeAccepted}) {
			t.Fatalf("submit %d should fit queue", i)
		}
	}
	if w.SubmitDelivery(Delivery{ID: "dropped", Outcome: OutcomeAccepted}) {
		t.Fatal("submission beyond capacity must be dropped")
	}
	if fm.get("webhook/dropped") != 1 {
		t.Fatalf("unexpected metrics: %+v", fm.counts)
	}
	// stopped writer also drops without panic
	w.mu.Lock()
	w.closed = true
	close(w.queue)
	w.mu.Unlock()
	if w.SubmitDelivery(Delivery{ID: "after-close"}) {
		t.Fatal("submit after close must fail")
	}
}

func TestWriterErrorRecordsFailed(t *testing.T) {
	store := &fakeStore{err: errors.New("db down")}
	fm := &fakeMetrics{}
	w := NewWriter(store, nil, testLogger())
	w.metrics = fm
	w.Start()
	w.SubmitDelivery(Delivery{ID: "id", Outcome: OutcomeAccepted})
	w.Stop(time.Second)
	if fm.get("webhook/failed") != 1 {
		t.Fatalf("expected failed metric, got %+v", fm.counts)
	}
}

func TestWriterDrainAndTimeout(t *testing.T) {
	store := &fakeStore{delay: 20 * time.Millisecond}
	w := NewWriter(store, nil, testLogger())
	if !w.SubmitDelivery(Delivery{ID: "pending", Outcome: OutcomeAccepted}) {
		t.Fatal("submit should work before start")
	}
	w.Start()
	w.Stop(time.Second)
	if got := store.eventsList(); len(got) != 1 || got[0] != "insert_delivery:pending" {
		t.Fatalf("pending record was not drained: %v", got)
	}

	block := make(chan struct{})
	blocking := &fakeStore{blockCh: block}
	w2 := NewWriter(blocking, nil, testLogger())
	w2.Start()
	w2.SubmitDelivery(Delivery{ID: "blocked", Outcome: OutcomeAccepted})
	start := time.Now()
	w2.Stop(30 * time.Millisecond)
	if time.Since(start) > time.Second {
		t.Fatal("Stop must respect timeout")
	}
	close(block)
	time.Sleep(10 * time.Millisecond)
}
