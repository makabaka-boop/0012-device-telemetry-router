package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"device-telemetry-router/internal/domain"
	"device-telemetry-router/internal/router"
	"device-telemetry-router/internal/service"
	"device-telemetry-router/internal/store"
)

type replayBoundaryStore struct {
	store.Storer
	events      map[string]*domain.Event
	rules       []domain.RouteRule
	deliveries  []domain.DeliveryRecord
	auditWrites int
}

func newReplayBoundaryStore() *replayBoundaryStore {
	return &replayBoundaryStore{events: map[string]*domain.Event{}}
}

func (s *replayBoundaryStore) GetEvent(_ context.Context, eventID string) (*domain.Event, error) {
	event := s.events[eventID]
	if event == nil {
		return nil, nil
	}
	copy := *event
	return &copy, nil
}

func (s *replayBoundaryStore) ListRules(_ context.Context, _ bool) ([]domain.RouteRule, error) {
	return append([]domain.RouteRule(nil), s.rules...), nil
}

func (s *replayBoundaryStore) ListDeliveriesByEvent(_ context.Context, eventID string) ([]domain.DeliveryRecord, error) {
	items := make([]domain.DeliveryRecord, 0)
	for _, delivery := range s.deliveries {
		if delivery.EventID == eventID {
			items = append(items, delivery)
		}
	}
	return items, nil
}

func (s *replayBoundaryStore) CreateDelivery(_ context.Context, delivery domain.DeliveryRecord) error {
	s.deliveries = append(s.deliveries, delivery)
	return nil
}

func (s *replayBoundaryStore) RecordAudit(_ context.Context, _, _, _, _, _ string, _ time.Time) error {
	s.auditWrites++
	return nil
}

func (s *replayBoundaryStore) InTx(ctx context.Context, fn store.TxFunc) error {
	return fn(ctx, s)
}

func TestPostReplayMissingEventReturnsNotFoundWithoutSideEffectsAndExistingEventSucceeds(t *testing.T) {
	t.Run("existing event", func(t *testing.T) {
		memory := newReplayBoundaryStore()
		memory.rules = []domain.RouteRule{{
			RuleID:  "r1",
			Name:    "temperature",
			Topic:   "sensors/temp",
			Matcher: domain.Matcher{Metrics: []string{"temperature"}},
			Enabled: true,
		}}
		memory.events["EV-EXISTS"] = &domain.Event{
			EventID:  "EV-EXISTS",
			DeviceID: "DEVICE01",
			TS:       time.Date(2026, time.August, 24, 12, 0, 0, 0, time.UTC),
			Metric:   "temperature",
			Value:    25.5,
			Unit:     "C",
			RouteKey: "temperature",
			Status:   domain.EventCreated,
		}
		server := &Server{svc: service.New(memory, memory, router.New(), 24*time.Hour)}

		response, panicValue := invokeReplayHandler(server, "EV-EXISTS")
		if panicValue != nil {
			t.Fatalf("POST /api/v1/events/EV-EXISTS/replay panicked: %v", panicValue)
		}
		if response.Code != http.StatusOK {
			t.Fatalf("POST /api/v1/events/EV-EXISTS/replay status = %d, want %d; body=%s", response.Code, http.StatusOK, response.Body.String())
		}
		body := response.Body.String()
		for _, expected := range []string{`"event_id":"EV-EXISTS"`, `"replayed_count":1`, `"r1"`} {
			if !strings.Contains(body, expected) {
				t.Errorf("successful replay response %q does not contain %q", body, expected)
			}
		}
		if len(memory.deliveries) != 1 {
			t.Fatalf("successful replay created %d deliveries, want 1", len(memory.deliveries))
		}
		if delivery := memory.deliveries[0]; delivery.EventID != "EV-EXISTS" || delivery.RuleID != "r1" || delivery.Status != domain.DeliveryPending {
			t.Errorf("successful replay delivery = %+v, want pending EV-EXISTS/r1 delivery", delivery)
		}
	})

	t.Run("missing event", func(t *testing.T) {
		memory := newReplayBoundaryStore()
		memory.rules = []domain.RouteRule{{
			RuleID:  "r1",
			Name:    "temperature",
			Topic:   "sensors/temp",
			Matcher: domain.Matcher{Metrics: []string{"temperature"}},
			Enabled: true,
		}}
		server := &Server{svc: service.New(memory, memory, router.New(), 24*time.Hour)}
		const eventID = "EV-NOT-FOUND"

		before, err := memory.GetEvent(context.Background(), eventID)
		if err != nil {
			t.Fatalf("query %s before replay: %v", eventID, err)
		}
		if before != nil {
			t.Fatalf("event %s exists before replay: %+v", eventID, before)
		}
		beforeEventCount := len(memory.events)
		beforeDeliveryCount := len(memory.deliveries)
		beforeAuditWrites := memory.auditWrites

		response, panicValue := invokeReplayHandler(server, eventID)
		if panicValue != nil {
			t.Errorf("POST /api/v1/events/EV-NOT-FOUND/replay panicked instead of returning an event-not-found response: %v", panicValue)
		}
		if response.Code != http.StatusNotFound {
			t.Errorf("POST /api/v1/events/EV-NOT-FOUND/replay status = %d, want %d; body=%s", response.Code, http.StatusNotFound, response.Body.String())
		}
		body := strings.ToLower(response.Body.String())
		if !strings.Contains(body, "event") || !strings.Contains(body, "not found") {
			t.Errorf("missing-event response %q does not clearly identify that the event was not found", response.Body.String())
		}

		after, err := memory.GetEvent(context.Background(), eventID)
		if err != nil {
			t.Fatalf("query %s after replay: %v", eventID, err)
		}
		if after != nil {
			t.Errorf("missing replay created event %s: %+v", eventID, after)
		}
		if len(memory.events) != beforeEventCount {
			t.Errorf("missing replay changed event count from %d to %d", beforeEventCount, len(memory.events))
		}
		if len(memory.deliveries) != beforeDeliveryCount {
			t.Errorf("missing replay changed delivery count from %d to %d", beforeDeliveryCount, len(memory.deliveries))
		}
		if memory.auditWrites != beforeAuditWrites {
			t.Errorf("missing replay changed audit writes from %d to %d", beforeAuditWrites, memory.auditWrites)
		}
	})
}

func invokeReplayHandler(server *Server, eventID string) (response *httptest.ResponseRecorder, panicValue any) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/events/"+eventID+"/replay", nil)
	request.Header.Set("Authorization", "Bearer valid-test-api-key")
	request.SetPathValue("event_id", eventID)
	response = httptest.NewRecorder()
	defer func() {
		panicValue = recover()
	}()
	server.handleReplayEvent(response, request)
	return response, nil
}
