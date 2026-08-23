package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"device-telemetry-router/internal/domain"
	"device-telemetry-router/internal/parser"
	"device-telemetry-router/internal/router"
	"device-telemetry-router/internal/service"
	"device-telemetry-router/internal/store"
)

// telemetryHTTPStore keeps the observable records needed by this handler test.
// The embedded interface supplies the rest of Storer's methods.
type telemetryHTTPStore struct {
	store.Storer
	devices    map[string]*domain.Device
	raws       map[string]*domain.RawMessage
	events     map[string]*domain.Event
	rules      []domain.RouteRule
	deliveries []domain.DeliveryRecord
}

func newTelemetryHTTPStore() *telemetryHTTPStore {
	return &telemetryHTTPStore{
		devices: map[string]*domain.Device{},
		raws:    map[string]*domain.RawMessage{},
		events:  map[string]*domain.Event{},
	}
}

func (f *telemetryHTTPStore) CreateDevice(_ context.Context, d domain.Device) error {
	if _, exists := f.devices[d.DeviceID]; exists {
		return fmt.Errorf("device already exists")
	}
	cp := d
	f.devices[d.DeviceID] = &cp
	return nil
}

func (f *telemetryHTTPStore) GetDevice(_ context.Context, id string) (*domain.Device, error) {
	if d := f.devices[id]; d != nil {
		cp := *d
		return &cp, nil
	}
	return nil, nil
}

func (f *telemetryHTTPStore) FindByDedupKey(_ context.Context, key string) (*domain.RawMessage, error) {
	if m := f.raws[key]; m != nil {
		cp := *m
		return &cp, nil
	}
	return nil, nil
}

func (f *telemetryHTTPStore) CreateEvent(_ context.Context, e domain.Event) (int64, error) {
	cp := e
	f.events[e.EventID] = &cp
	return int64(len(f.events)), nil
}

func (f *telemetryHTTPStore) GetEvent(_ context.Context, id string) (*domain.Event, error) {
	if e := f.events[id]; e != nil {
		cp := *e
		return &cp, nil
	}
	return nil, nil
}

func (f *telemetryHTTPStore) InsertRaw(_ context.Context, m domain.RawMessage) (int64, error) {
	if _, exists := f.raws[m.DedupKey]; exists {
		return 0, fmt.Errorf("raw message already exists")
	}
	cp := m
	f.raws[m.DedupKey] = &cp
	return int64(len(f.raws)), nil
}

func (f *telemetryHTTPStore) TouchSeen(_ context.Context, id string, at time.Time) error {
	if d := f.devices[id]; d != nil {
		d.LastSeenAt = &at
	}
	return nil
}

func (f *telemetryHTTPStore) ListRules(_ context.Context, _ bool) ([]domain.RouteRule, error) {
	out := make([]domain.RouteRule, len(f.rules))
	copy(out, f.rules)
	return out, nil
}

func (f *telemetryHTTPStore) CreateDelivery(_ context.Context, d domain.DeliveryRecord) error {
	f.deliveries = append(f.deliveries, d)
	return nil
}

func (f *telemetryHTTPStore) QueryEvents(_ context.Context, fq store.EventFilter) ([]domain.Event, int64, error) {
	out := make([]domain.Event, 0, len(f.events))
	for _, e := range f.events {
		if fq.DeviceID != "" && e.DeviceID != fq.DeviceID {
			continue
		}
		if fq.Metric != "" && e.Metric != fq.Metric {
			continue
		}
		out = append(out, *e)
	}
	return out, int64(len(out)), nil
}

type wrappingTelemetryTx struct{ storer *telemetryHTTPStore }

func (tx wrappingTelemetryTx) InTx(ctx context.Context, fn store.TxFunc) error {
	if err := fn(ctx, tx.storer); err != nil {
		return fmt.Errorf("transaction callback failed: %w", err)
	}
	return nil
}

func decodeTelemetryResult(t *testing.T, rr *httptest.ResponseRecorder) service.TelemetryResult {
	t.Helper()
	var result service.TelemetryResult
	if err := json.NewDecoder(rr.Body).Decode(&result); err != nil {
		t.Fatalf("decode telemetry response: %v; body=%q", err, rr.Body.String())
	}
	return result
}

func TestTelemetryDuplicateRetryReturnsOKAndReusesEvent(t *testing.T) {
	ctx := context.Background()
	f := newTelemetryHTTPStore()
	f.rules = []domain.RouteRule{{
		RuleID:  "temperature-rule",
		Name:    "temperature",
		Topic:   "telemetry.temperature",
		Matcher: domain.Matcher{Metrics: []string{"temperature"}},
		Enabled: true,
	}}
	svc := service.New(f, wrappingTelemetryTx{storer: f}, router.New(), -time.Second)
	srv := &Server{svc: svc}

	if _, err := svc.RegisterDevice(ctx, "DEVICE01", "test", "v1", nil); err != nil {
		t.Fatalf("register device: %v", err)
	}
	raw := parser.BuildMessage("DEVICE01", time.Now().UTC(), "temperature", 25.5, "C")

	firstReq := httptest.NewRequest(http.MethodPost, "/telemetry", strings.NewReader(`{"raw_text":`+quoteJSON(raw)+`}`))
	first := httptest.NewRecorder()
	srv.handleTelemetry(first, firstReq)
	if first.Code != http.StatusCreated {
		t.Fatalf("first telemetry request status = %d, want 201; body=%q", first.Code, first.Body.String())
	}
	firstResult := decodeTelemetryResult(t, first)
	if firstResult.EventID == "" || firstResult.Duplicate {
		t.Fatalf("first response = %+v, want a new event", firstResult)
	}

	secondReq := httptest.NewRequest(http.MethodPost, "/telemetry", strings.NewReader(`{"raw_text":`+quoteJSON(raw)+`}`))
	second := httptest.NewRecorder()
	srv.handleTelemetry(second, secondReq)
	if second.Code == http.StatusInternalServerError {
		t.Fatalf("duplicate telemetry retry returned HTTP 500: %s", second.Body.String())
	}
	if second.Code != http.StatusOK {
		t.Fatalf("duplicate telemetry retry status = %d, want 200; body=%q", second.Code, second.Body.String())
	}
	secondResult := decodeTelemetryResult(t, second)
	if !secondResult.Duplicate {
		t.Fatalf("duplicate response = %+v, want duplicate=true", secondResult)
	}
	if secondResult.EventID != firstResult.EventID {
		t.Fatalf("duplicate response event_id = %q, want original %q", secondResult.EventID, firstResult.EventID)
	}

	events, total, err := f.QueryEvents(ctx, store.EventFilter{DeviceID: "DEVICE01"})
	if err != nil {
		t.Fatalf("query events: %v", err)
	}
	if total != 1 || len(events) != 1 || events[0].EventID != firstResult.EventID {
		t.Fatalf("event query = total %d, events %+v; want one original event", total, events)
	}
	if len(f.raws) != 1 {
		t.Fatalf("raw message count = %d, want 1", len(f.raws))
	}
	for _, m := range f.raws {
		if m.EventID == nil || *m.EventID != firstResult.EventID || m.RawText != raw {
			t.Fatalf("stored raw message = %+v, want original event and payload", m)
		}
	}
	if len(f.deliveries) != 1 || f.deliveries[0].EventID != firstResult.EventID {
		t.Fatalf("delivery records = %+v, want one record for original event", f.deliveries)
	}
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
