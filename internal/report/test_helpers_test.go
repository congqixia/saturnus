package report

import (
	"context"
	"testing"
	"time"

	"saturnus/internal/store"
)

// fakeSender records sends and can be configured to fail every send.
type fakeSender struct {
	enabled bool
	err     error
	sent    []string
}

func (f *fakeSender) Enabled() bool { return f.enabled }

func (f *fakeSender) SendText(idType, id, text string) error {
	f.sent = append(f.sent, idType+":"+id)
	return f.err
}

// fakeCollector returns fixed events (or an error) and records the window it
// was asked for.
type fakeCollector struct {
	name   string
	events []Event
	err    error
	since  time.Time
	until  time.Time
}

func (f *fakeCollector) Name() string { return f.name }

func (f *fakeCollector) Collect(ctx context.Context, since, until time.Time) ([]Event, error) {
	f.since, f.until = since, until
	return f.events, f.err
}

// newTestService builds a Service with a fake collector factory and an
// optional sender. The config must be non-nil.
func newTestService(t *testing.T, cfg *Config, sender *fakeSender) (*Service, *store.Store, *fakeCollector) {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	svc := New(st, sender, *cfg)
	fc := &fakeCollector{name: "changes"}
	svc.collectorFactory = func(name string, item Item, bin string) (Collector, error) {
		if name != "changes" {
			t.Fatalf("unexpected collector name %q", name)
		}
		fc.name = name
		return fc, nil
	}
	return svc, st, fc
}

// testEvent builds one event with a fixed time for determinism.
func testEvent(org, instance, action string, at time.Time) Event {
	return Event{
		Source:     "changes",
		OrgID:      org,
		OrgName:    org,
		InstanceID: instance,
		Action:     action,
		Status:     7,
		Time:       at,
		Change:     action,
	}
}
