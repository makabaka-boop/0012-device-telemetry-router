package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"device-telemetry-router/internal/dedup"
	"device-telemetry-router/internal/domain"
	"device-telemetry-router/internal/parser"
	"device-telemetry-router/internal/router"
	"device-telemetry-router/internal/service"
	"device-telemetry-router/internal/store"
)

type telemetryContextStore struct {
	store.Storer
	devices    map[string]*domain.Device
	raws       map[string]*domain.RawMessage
	events     map[string]*domain.Event
	rules      []domain.RouteRule
	deliveries []domain.DeliveryRecord
}

func newTelemetryContextStore() *telemetryContextStore {
	return &telemetryContextStore{
		devices: make(map[string]*domain.Device),
		raws:    make(map[string]*domain.RawMessage),
		events:  make(map[string]*domain.Event),
	}
}

func (s *telemetryContextStore) CreateDevice(ctx context.Context, device domain.Device) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	copy := device
	s.devices[device.DeviceID] = &copy
	return nil
}

func (s *telemetryContextStore) GetDevice(ctx context.Context, deviceID string) (*domain.Device, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	device := s.devices[deviceID]
	if device == nil {
		return nil, nil
	}
	copy := *device
	return &copy, nil
}

func (s *telemetryContextStore) TouchSeen(ctx context.Context, deviceID string, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if device := s.devices[deviceID]; device != nil {
		seen := at
		device.LastSeenAt = &seen
		device.UpdatedAt = at
	}
	return nil
}

func (s *telemetryContextStore) FindByDedupKey(ctx context.Context, key string) (*domain.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw := s.raws[key]
	if raw == nil {
		return nil, nil
	}
	copy := *raw
	return &copy, nil
}

func (s *telemetryContextStore) CreateEvent(ctx context.Context, event domain.Event) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	copy := event
	s.events[event.EventID] = &copy
	return int64(len(s.events)), nil
}

func (s *telemetryContextStore) InsertRaw(ctx context.Context, raw domain.RawMessage) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	copy := raw
	s.raws[raw.DedupKey] = &copy
	return int64(len(s.raws)), nil
}

func (s *telemetryContextStore) QueryEvents(ctx context.Context, filter store.EventFilter) ([]domain.Event, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	events := make([]domain.Event, 0, len(s.events))
	for _, event := range s.events {
		if filter.DeviceID != "" && event.DeviceID != filter.DeviceID {
			continue
		}
		if filter.Metric != "" && event.Metric != filter.Metric {
			continue
		}
		events = append(events, *event)
	}
	return events, int64(len(events)), nil
}

func (s *telemetryContextStore) ListRules(ctx context.Context, includeDeleted bool) ([]domain.RouteRule, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rules := make([]domain.RouteRule, 0, len(s.rules))
	for _, rule := range s.rules {
		if !includeDeleted && rule.DeletedAt != nil {
			continue
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func (s *telemetryContextStore) CreateDelivery(ctx context.Context, delivery domain.DeliveryRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	delivery.ID = int64(len(s.deliveries) + 1)
	s.deliveries = append(s.deliveries, delivery)
	return nil
}

func (s *telemetryContextStore) InTx(ctx context.Context, fn store.TxFunc) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(ctx, s)
}

func TestHandleTelemetryPersistsValidMessageAndUpdatesDevice(t *testing.T) {
	const (
		deviceID = "DEVICE01"
		metric   = "temperature"
		topic    = "sensors/temperature"
		ruleID   = "temperature-route"
	)

	persistence := newTelemetryContextStore()
	svc := service.New(persistence, persistence, router.New(), 24*time.Hour)
	device, err := svc.RegisterDevice(context.Background(), deviceID, "active sensor", "v1", nil)
	if err != nil {
		t.Fatalf("register active device: %v", err)
	}
	if device.Status != domain.DeviceActive {
		t.Fatalf("registered device status = %q, want %q", device.Status, domain.DeviceActive)
	}
	persistence.rules = []domain.RouteRule{{
		RuleID:  ruleID,
		Name:    "temperature delivery",
		Topic:   topic,
		Matcher: domain.Matcher{Metrics: []string{metric}},
		Enabled: true,
	}}

	telemetryTime := time.Date(2026, time.August, 24, 9, 30, 0, 0, time.UTC)
	rawText := parser.BuildMessage(deviceID, telemetryTime, metric, 25.5, "C")
	body, err := json.Marshal(telemetryReq{RawText: rawText})
	if err != nil {
		t.Fatalf("marshal telemetry request: %v", err)
	}

	requestStarted := time.Now().UTC()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/telemetry", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	server := &Server{svc: svc}
	server.handleTelemetry(recorder, req)
	requestFinished := time.Now().UTC()

	responseBody := recorder.Body.Bytes()
	if recorder.Code != http.StatusCreated {
		t.Errorf("POST /api/v1/telemetry status = %d, want %d; response body: %s", recorder.Code, http.StatusCreated, responseBody)
	}
	var result service.TelemetryResult
	if err := json.Unmarshal(responseBody, &result); err != nil {
		t.Errorf("decode telemetry response %q: %v", responseBody, err)
	}
	if result.EventID == "" {
		t.Error("POST /api/v1/telemetry returned an empty event_id")
	}
	if result.Duplicate {
		t.Error("first telemetry submission was reported as a duplicate")
	}
	if len(result.MatchedRules) != 1 || result.MatchedRules[0] != ruleID {
		t.Errorf("matched_rules = %v, want [%s]", result.MatchedRules, ruleID)
	}
	if len(result.Topics) != 1 || result.Topics[0] != topic {
		t.Errorf("topics = %v, want [%s]", result.Topics, topic)
	}

	events, total, err := persistence.QueryEvents(context.Background(), store.EventFilter{DeviceID: deviceID, Metric: metric})
	if err != nil {
		t.Errorf("query persisted events: %v", err)
	} else if total != 1 || len(events) != 1 {
		t.Errorf("persisted event query returned total=%d len=%d, want one event", total, len(events))
	} else {
		event := events[0]
		if event.EventID == "" || event.EventID != result.EventID {
			t.Errorf("persisted event_id = %q, response event_id = %q", event.EventID, result.EventID)
		}
		if event.DeviceID != deviceID || event.Metric != metric || event.Value != 25.5 || event.Unit != "C" {
			t.Errorf("persisted event = %+v, want submitted telemetry values", event)
		}
		if event.Status != domain.EventCreated {
			t.Errorf("persisted event status = %q, want %q", event.Status, domain.EventCreated)
		}
	}

	dedupKey := dedup.Key(deviceID, telemetryTime, metric, 25.5, "C")
	persistedRaw, err := persistence.FindByDedupKey(context.Background(), dedupKey)
	if err != nil {
		t.Errorf("query persisted raw telemetry: %v", err)
	} else if persistedRaw == nil {
		t.Error("raw telemetry query returned no record for the submitted message")
	} else {
		if persistedRaw.RawText != rawText || persistedRaw.DeviceID != deviceID {
			t.Errorf("persisted raw telemetry = %+v, want submitted message", persistedRaw)
		}
		if persistedRaw.Status != domain.RawParsed {
			t.Errorf("persisted raw status = %q, want %q", persistedRaw.Status, domain.RawParsed)
		}
		if persistedRaw.EventID == nil || *persistedRaw.EventID != result.EventID {
			t.Errorf("persisted raw event_id = %v, response event_id = %q", persistedRaw.EventID, result.EventID)
		}
	}

	updatedDevice, err := persistence.GetDevice(context.Background(), deviceID)
	if err != nil {
		t.Errorf("query device after telemetry: %v", err)
	} else if updatedDevice == nil {
		t.Error("registered device disappeared after telemetry")
	} else if updatedDevice.LastSeenAt == nil {
		t.Error("device last_seen_at was not updated after valid telemetry")
	} else if updatedDevice.LastSeenAt.Before(requestStarted) || updatedDevice.LastSeenAt.After(requestFinished) {
		t.Errorf("device last_seen_at = %s, want a time between %s and %s", updatedDevice.LastSeenAt, requestStarted, requestFinished)
	}

	if len(persistence.deliveries) != 1 {
		t.Errorf("persisted deliveries = %d, want one matching delivery", len(persistence.deliveries))
	} else {
		delivery := persistence.deliveries[0]
		if delivery.EventID != result.EventID || delivery.RuleID != ruleID || delivery.Topic != topic {
			t.Errorf("persisted delivery = %+v, want event %q, rule %q, topic %q", delivery, result.EventID, ruleID, topic)
		}
		if delivery.Status != domain.DeliveryPending {
			t.Errorf("persisted delivery status = %q, want %q", delivery.Status, domain.DeliveryPending)
		}
	}
}
