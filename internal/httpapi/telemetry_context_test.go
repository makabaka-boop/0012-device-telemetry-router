package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"device-telemetry-router/internal/auth"
	"device-telemetry-router/internal/dedup"
	"device-telemetry-router/internal/domain"
	"device-telemetry-router/internal/parser"
	"device-telemetry-router/internal/router"
	"device-telemetry-router/internal/service"
	"device-telemetry-router/internal/store"
)

const telemetryTestOperator = "telemetry-operator"

// testOperatorContext models the request context produced by authentication.
// Its identity is checked through auth.OperatorFromContext before the request.
type testOperatorContext struct {
	context.Context
	operator string
}

func (c testOperatorContext) Value(any) any {
	return c.operator
}

func TestTelemetryPostWithOperatorCommitsEventRawDeliveryAndLastSeen(t *testing.T) {
	db := newTelemetryMemoryStore()
	baseline := time.Date(2024, time.January, 2, 3, 4, 5, 0, time.UTC)
	db.devices["DEVICE01"] = &domain.Device{
		DeviceID:        "DEVICE01",
		Name:            "test device",
		ProtocolVersion: "v1",
		Status:          domain.DeviceActive,
		LastSeenAt:      &baseline,
		CreatedAt:       baseline,
		UpdatedAt:       baseline,
	}
	db.rules["temperature-route"] = &domain.RouteRule{
		RuleID:  "temperature-route",
		Name:    "temperature route",
		Topic:   "telemetry/temperature",
		Matcher: domain.Matcher{Metrics: []string{"temperature"}},
		Enabled: true,
	}

	svc := service.New(db, db, router.New(), 24*time.Hour)
	server := &Server{svc: svc}
	rawText := parser.BuildMessage(
		"DEVICE01",
		time.Now().UTC().Truncate(time.Second),
		"temperature",
		25.5,
		"C",
	)
	payload, err := json.Marshal(telemetryReq{RawText: rawText})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/telemetry", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(testOperatorContext{Context: req.Context(), operator: telemetryTestOperator})
	if operator, ok := auth.OperatorFromContext(req.Context()); !ok || operator != telemetryTestOperator {
		t.Fatalf("request operator = %q, ok = %v", operator, ok)
	}

	recorder := httptest.NewRecorder()
	server.handleTelemetry(recorder, req)
	body := recorder.Body.String()

	var response service.TelemetryResult
	if recorder.Code == http.StatusCreated {
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Errorf("decode 201 response %q: %v", body, err)
		}
	} else {
		t.Errorf(
			"POST /api/v1/telemetry: want status 201, got %d; response=%q; store_error=%v",
			recorder.Code,
			body,
			db.lastContextErr,
		)
		if recorder.Code != http.StatusInternalServerError {
			t.Errorf("defect response status: want stable 500, got %d", recorder.Code)
		}
		if !errors.Is(db.lastContextErr, context.Canceled) {
			t.Errorf("defect store error: want context cancellation, got %v", db.lastContextErr)
		}
		if !strings.Contains(strings.ToLower(body), context.Canceled.Error()) {
			t.Errorf("defect response body: want cancellation detail, got %q", body)
		}
	}
	if response.Duplicate {
		t.Error("first valid telemetry response marked duplicate")
	}
	if response.EventID == "" {
		t.Error("response event_id is empty")
	}
	if len(response.MatchedRules) != 1 || response.MatchedRules[0] != "temperature-route" {
		t.Errorf("matched_rules = %v, want [temperature-route]", response.MatchedRules)
	}
	if len(response.Topics) != 1 || response.Topics[0] != "telemetry/temperature" {
		t.Errorf("topics = %v, want [telemetry/temperature]", response.Topics)
	}
	if db.observedOperator != telemetryTestOperator {
		t.Errorf("service operator = %q, want %q", db.observedOperator, telemetryTestOperator)
	}

	queryCtx := context.Background()
	events, total, err := db.QueryEvents(queryCtx, store.EventFilter{DeviceID: "DEVICE01"})
	if err != nil {
		t.Errorf("query events: %v", err)
	}
	if total != 1 || len(events) != 1 {
		t.Errorf("persisted events: total=%d rows=%d, want one", total, len(events))
	} else {
		if events[0].EventID != response.EventID {
			t.Errorf("persisted event_id = %q, response event_id = %q", events[0].EventID, response.EventID)
		}
		if events[0].DeviceID != "DEVICE01" || events[0].Metric != "temperature" || events[0].Status != domain.EventCreated {
			t.Errorf("persisted event = {device:%q metric:%q status:%q}, want submitted created event", events[0].DeviceID, events[0].Metric, events[0].Status)
		}
	}

	parsed, err := parser.ParseMessage(rawText, time.Now().UTC())
	if err != nil {
		t.Fatalf("parse test telemetry: %v", err)
	}
	dedupKey := dedup.Key(parsed.DeviceID, parsed.TS, parsed.Metric, parsed.Value, parsed.Unit)
	rawAuditRecord, err := db.FindByDedupKey(queryCtx, dedupKey)
	if err != nil {
		t.Errorf("query raw_message audit record: %v", err)
	}
	if rawAuditRecord == nil {
		t.Error("persisted raw_message audit record: want one, got none")
	} else {
		if rawAuditRecord.DeviceID != "DEVICE01" || rawAuditRecord.RawText != rawText || rawAuditRecord.Status != domain.RawParsed {
			t.Errorf(
				"persisted raw_message audit record = {device:%q raw_text:%q status:%q}, want submitted device and text with parsed status",
				rawAuditRecord.DeviceID,
				rawAuditRecord.RawText,
				rawAuditRecord.Status,
			)
		}
		if rawAuditRecord.DedupKey != dedupKey || rawAuditRecord.ChecksumReceived != parsed.Checksum || rawAuditRecord.ChecksumExpected != parsed.Checksum {
			t.Errorf(
				"persisted raw_message audit integrity = {dedup_key:%q received:%q expected:%q}, want {%q %q %q}",
				rawAuditRecord.DedupKey,
				rawAuditRecord.ChecksumReceived,
				rawAuditRecord.ChecksumExpected,
				dedupKey,
				parsed.Checksum,
				parsed.Checksum,
			)
		}
		if rawAuditRecord.EventID == nil || *rawAuditRecord.EventID == "" {
			t.Errorf("persisted raw_message audit event_id = %v, want linked event", rawAuditRecord.EventID)
		} else if *rawAuditRecord.EventID != response.EventID {
			t.Errorf("persisted raw_message audit event_id = %q, response event_id = %q", *rawAuditRecord.EventID, response.EventID)
		}
	}

	eventID := response.EventID
	if eventID == "" && len(events) == 1 {
		eventID = events[0].EventID
	}
	deliveries, err := db.ListDeliveriesByEvent(queryCtx, eventID)
	if err != nil {
		t.Errorf("query deliveries: %v", err)
	}
	if len(deliveries) != 1 {
		t.Errorf("persisted deliveries for event %q: got %d, want one", eventID, len(deliveries))
	} else {
		delivery := deliveries[0]
		if delivery.RuleID != "temperature-route" || delivery.Topic != "telemetry/temperature" || delivery.Status != domain.DeliveryPending {
			t.Errorf("persisted delivery = {rule:%q topic:%q status:%q}, want matching pending route", delivery.RuleID, delivery.Topic, delivery.Status)
		}
	}

	device, err := db.GetDevice(queryCtx, "DEVICE01")
	if err != nil {
		t.Errorf("query device: %v", err)
	}
	if device == nil {
		t.Error("query device: active device disappeared")
	} else {
		if device.Status != domain.DeviceActive {
			t.Errorf("device status = %q, want active", device.Status)
		}
		if device.LastSeenAt == nil || !device.LastSeenAt.After(baseline) {
			t.Errorf("device last_seen_at = %v, want a time after %v", device.LastSeenAt, baseline)
		}
	}
}

type telemetryMemoryStore struct {
	devices          map[string]*domain.Device
	raws             map[string]*domain.RawMessage
	events           map[string]*domain.Event
	rules            map[string]*domain.RouteRule
	changes          map[string][]domain.RouteRuleChangeLog
	deliveries       []domain.DeliveryRecord
	observedOperator string
	lastContextErr   error
}

func newTelemetryMemoryStore() *telemetryMemoryStore {
	return &telemetryMemoryStore{
		devices: map[string]*domain.Device{},
		raws:    map[string]*domain.RawMessage{},
		events:  map[string]*domain.Event{},
		rules:   map[string]*domain.RouteRule{},
		changes: map[string][]domain.RouteRuleChangeLog{},
	}
}

func (m *telemetryMemoryStore) checkContext(ctx context.Context) error {
	m.observedOperator = service.OperatorFrom(ctx)
	if err := ctx.Err(); err != nil {
		m.lastContextErr = err
		return err
	}
	return nil
}

func (m *telemetryMemoryStore) clone() *telemetryMemoryStore {
	clone := newTelemetryMemoryStore()
	for id, device := range m.devices {
		copy := *device
		if device.LastSeenAt != nil {
			lastSeen := *device.LastSeenAt
			copy.LastSeenAt = &lastSeen
		}
		clone.devices[id] = &copy
	}
	for key, raw := range m.raws {
		copy := *raw
		if raw.EventID != nil {
			eventID := *raw.EventID
			copy.EventID = &eventID
		}
		clone.raws[key] = &copy
	}
	for id, event := range m.events {
		copy := *event
		clone.events[id] = &copy
	}
	for id, rule := range m.rules {
		copy := *rule
		clone.rules[id] = &copy
	}
	for id, changes := range m.changes {
		clone.changes[id] = append([]domain.RouteRuleChangeLog(nil), changes...)
	}
	clone.deliveries = append([]domain.DeliveryRecord(nil), m.deliveries...)
	clone.observedOperator = m.observedOperator
	clone.lastContextErr = m.lastContextErr
	return clone
}

func (m *telemetryMemoryStore) InTx(ctx context.Context, fn store.TxFunc) error {
	if err := m.checkContext(ctx); err != nil {
		return err
	}
	tx := m.clone()
	if err := fn(ctx, tx); err != nil {
		m.observedOperator = tx.observedOperator
		m.lastContextErr = tx.lastContextErr
		return err
	}
	if err := tx.checkContext(ctx); err != nil {
		m.observedOperator = tx.observedOperator
		m.lastContextErr = tx.lastContextErr
		return err
	}
	*m = *tx
	return nil
}

func (m *telemetryMemoryStore) CreateDevice(ctx context.Context, device domain.Device) error {
	if err := m.checkContext(ctx); err != nil {
		return err
	}
	copy := device
	m.devices[device.DeviceID] = &copy
	return nil
}

func (m *telemetryMemoryStore) GetDevice(ctx context.Context, id string) (*domain.Device, error) {
	if err := m.checkContext(ctx); err != nil {
		return nil, err
	}
	device := m.devices[id]
	if device == nil {
		return nil, nil
	}
	copy := *device
	return &copy, nil
}

func (m *telemetryMemoryStore) ListDevices(ctx context.Context) ([]domain.Device, error) {
	if err := m.checkContext(ctx); err != nil {
		return nil, err
	}
	devices := make([]domain.Device, 0, len(m.devices))
	for _, device := range m.devices {
		devices = append(devices, *device)
	}
	return devices, nil
}

func (m *telemetryMemoryStore) SetStatus(ctx context.Context, id string, status domain.DeviceStatus) error {
	if err := m.checkContext(ctx); err != nil {
		return err
	}
	if device := m.devices[id]; device != nil {
		device.Status = status
	}
	return nil
}

func (m *telemetryMemoryStore) TouchSeen(ctx context.Context, id string, at time.Time) error {
	if err := m.checkContext(ctx); err != nil {
		return err
	}
	if device := m.devices[id]; device != nil {
		device.LastSeenAt = &at
		device.UpdatedAt = at
	}
	return nil
}

func (m *telemetryMemoryStore) InsertRaw(ctx context.Context, raw domain.RawMessage) (int64, error) {
	if err := m.checkContext(ctx); err != nil {
		return 0, err
	}
	copy := raw
	copy.ID = int64(len(m.raws) + 1)
	m.raws[raw.DedupKey] = &copy
	return copy.ID, nil
}

func (m *telemetryMemoryStore) FindByDedupKey(ctx context.Context, key string) (*domain.RawMessage, error) {
	if err := m.checkContext(ctx); err != nil {
		return nil, err
	}
	raw := m.raws[key]
	if raw == nil {
		return nil, nil
	}
	copy := *raw
	return &copy, nil
}

func (m *telemetryMemoryStore) CreateEvent(ctx context.Context, event domain.Event) (int64, error) {
	if err := m.checkContext(ctx); err != nil {
		return 0, err
	}
	copy := event
	m.events[event.EventID] = &copy
	return int64(len(m.events)), nil
}

func (m *telemetryMemoryStore) GetEvent(ctx context.Context, id string) (*domain.Event, error) {
	if err := m.checkContext(ctx); err != nil {
		return nil, err
	}
	event := m.events[id]
	if event == nil {
		return nil, nil
	}
	copy := *event
	return &copy, nil
}

func (m *telemetryMemoryStore) QueryEvents(ctx context.Context, filter store.EventFilter) ([]domain.Event, int64, error) {
	if err := m.checkContext(ctx); err != nil {
		return nil, 0, err
	}
	events := make([]domain.Event, 0, len(m.events))
	for _, event := range m.events {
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

func (m *telemetryMemoryStore) CreateRule(ctx context.Context, rule domain.RouteRule) (int64, error) {
	if err := m.checkContext(ctx); err != nil {
		return 0, err
	}
	copy := rule
	m.rules[rule.RuleID] = &copy
	return int64(len(m.rules)), nil
}

func (m *telemetryMemoryStore) GetRule(ctx context.Context, id string) (*domain.RouteRule, error) {
	if err := m.checkContext(ctx); err != nil {
		return nil, err
	}
	rule := m.rules[id]
	if rule == nil {
		return nil, nil
	}
	copy := *rule
	return &copy, nil
}

func (m *telemetryMemoryStore) UpdateRule(ctx context.Context, rule domain.RouteRule) error {
	if err := m.checkContext(ctx); err != nil {
		return err
	}
	copy := rule
	m.rules[rule.RuleID] = &copy
	return nil
}

func (m *telemetryMemoryStore) SoftDelete(ctx context.Context, id string, at time.Time) error {
	if err := m.checkContext(ctx); err != nil {
		return err
	}
	if rule := m.rules[id]; rule != nil {
		rule.DeletedAt = &at
		rule.Enabled = false
	}
	return nil
}

func (m *telemetryMemoryStore) ListRules(ctx context.Context, includeDeleted bool) ([]domain.RouteRule, error) {
	if err := m.checkContext(ctx); err != nil {
		return nil, err
	}
	rules := make([]domain.RouteRule, 0, len(m.rules))
	for _, rule := range m.rules {
		if !includeDeleted && rule.DeletedAt != nil {
			continue
		}
		rules = append(rules, *rule)
	}
	return rules, nil
}

func (m *telemetryMemoryStore) ChangeLog(ctx context.Context, id string) ([]domain.RouteRuleChangeLog, error) {
	if err := m.checkContext(ctx); err != nil {
		return nil, err
	}
	return append([]domain.RouteRuleChangeLog(nil), m.changes[id]...), nil
}

func (m *telemetryMemoryStore) AppendChange(ctx context.Context, change domain.RouteRuleChangeLog) error {
	if err := m.checkContext(ctx); err != nil {
		return err
	}
	m.changes[change.RuleID] = append(m.changes[change.RuleID], change)
	return nil
}

func (m *telemetryMemoryStore) CreateDelivery(ctx context.Context, delivery domain.DeliveryRecord) error {
	if err := m.checkContext(ctx); err != nil {
		return err
	}
	delivery.ID = int64(len(m.deliveries) + 1)
	m.deliveries = append(m.deliveries, delivery)
	return nil
}

func (m *telemetryMemoryStore) PendingCount(ctx context.Context) (int64, error) {
	if err := m.checkContext(ctx); err != nil {
		return 0, err
	}
	var count int64
	for _, delivery := range m.deliveries {
		if delivery.Status == domain.DeliveryPending {
			count++
		}
	}
	return count, nil
}

func (m *telemetryMemoryStore) ListDueDeliveries(ctx context.Context, now time.Time, limit int) ([]domain.DeliveryRecord, error) {
	if err := m.checkContext(ctx); err != nil {
		return nil, err
	}
	return nil, nil
}

func (m *telemetryMemoryStore) ListDeliveriesByEvent(ctx context.Context, eventID string) ([]domain.DeliveryRecord, error) {
	if err := m.checkContext(ctx); err != nil {
		return nil, err
	}
	deliveries := []domain.DeliveryRecord{}
	for _, delivery := range m.deliveries {
		if delivery.EventID == eventID {
			deliveries = append(deliveries, delivery)
		}
	}
	return deliveries, nil
}

func (m *telemetryMemoryStore) MarkDelivered(ctx context.Context, id int64, at time.Time) error {
	return m.checkContext(ctx)
}

func (m *telemetryMemoryStore) MarkFailed(ctx context.Context, id int64, attempt int, lastErr string, nextRetry time.Time) error {
	return m.checkContext(ctx)
}

func (m *telemetryMemoryStore) MarkDead(ctx context.Context, id int64, lastErr string, at time.Time) error {
	return m.checkContext(ctx)
}

func (m *telemetryMemoryStore) RecordAudit(ctx context.Context, keyHash, action, operator, remote, path string, at time.Time) error {
	return m.checkContext(ctx)
}

func (m *telemetryMemoryStore) ListAudit(ctx context.Context, limit int) ([]domain.APIKeyAudit, error) {
	if err := m.checkContext(ctx); err != nil {
		return nil, err
	}
	return nil, nil
}

func (m *telemetryMemoryStore) DeviceCount(ctx context.Context) (int64, error) {
	if err := m.checkContext(ctx); err != nil {
		return 0, err
	}
	return int64(len(m.devices)), nil
}

func (m *telemetryMemoryStore) EventCount(ctx context.Context) (int64, error) {
	if err := m.checkContext(ctx); err != nil {
		return 0, err
	}
	return int64(len(m.events)), nil
}

func (m *telemetryMemoryStore) UpdateEventStatus(ctx context.Context, eventID string, status domain.EventStatus) error {
	if err := m.checkContext(ctx); err != nil {
		return err
	}
	if event := m.events[eventID]; event != nil {
		event.Status = status
	}
	return nil
}
