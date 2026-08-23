package httpapi

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"device-telemetry-router/internal/domain"
	"device-telemetry-router/internal/router"
	"device-telemetry-router/internal/service"
	"device-telemetry-router/internal/store"
)

var eventDriverSequence uint64

func TestEventListReturnsPersistedMatchingEvent(t *testing.T) {
	db := openEventFixtureDB(t)
	pgStore := store.New(db)
	svc := service.New(pgStore, pgStore, router.New(), 24*time.Hour)
	server := &Server{svc: svc}
	ctx := context.Background()

	written := domain.Event{
		EventID:  "evt-list-visible-001",
		DeviceID: "DEVICE-VISIBLE-01",
		TS:       time.Date(2026, time.August, 23, 9, 30, 0, 0, time.UTC),
		Metric:   "temperature",
		Value:    26.5,
		Unit:     "C",
		DedupKey: "dedup-visible-001",
		RouteKey: "temperature",
		Status:   domain.EventCreated,
		ParsedAt: time.Date(2026, time.August, 23, 9, 30, 1, 0, time.UTC),
	}
	writtenID, err := pgStore.CreateEvent(ctx, written)
	if err != nil {
		t.Fatalf("persist matching event: %v", err)
	}
	if writtenID < 1 {
		t.Fatalf("persist matching event returned invalid row id %d", writtenID)
	}

	listRequest := httptest.NewRequest(http.MethodGet,
		"/events?page=1&size=10&device_id=DEVICE-VISIBLE-01&metric=temperature", nil)
	listResponse := httptest.NewRecorder()
	server.handleListEvents(listResponse, listRequest)

	var page service.EventPage
	if err := json.Unmarshal(listResponse.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode list response (status %d, body %q): %v",
			listResponse.Code, listResponse.Body.String(), err)
	}

	detailRequest := httptest.NewRequest(http.MethodGet, "/events/"+written.EventID, nil)
	detailRequest.SetPathValue("event_id", written.EventID)
	detailResponse := httptest.NewRecorder()
	server.handleGetEvent(detailResponse, detailRequest)

	var detail domain.Event
	if err := json.Unmarshal(detailResponse.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode detail response (status %d, body %q): %v",
			detailResponse.Code, detailResponse.Body.String(), err)
	}

	if listResponse.Code != http.StatusOK {
		t.Errorf("list status = %d, want %d; body=%s",
			listResponse.Code, http.StatusOK, listResponse.Body.String())
	}
	if page.Total != 1 {
		t.Errorf("filtered list total = %d, want 1", page.Total)
	}
	if page.Page != 1 || page.Size != 10 {
		t.Errorf("filtered list pagination = page %d size %d, want page 1 size 10", page.Page, page.Size)
	}
	if int64(len(page.Items)) != page.Total {
		t.Errorf("filtered list is inconsistent: total=%d but items=%d; response=%s",
			page.Total, len(page.Items), listResponse.Body.String())
	}
	if len(page.Items) == 1 {
		item := page.Items[0]
		if item.EventID != written.EventID || item.DeviceID != written.DeviceID || item.Metric != written.Metric {
			t.Errorf("filtered list item = event %q device %q metric %q, want event %q device %q metric %q",
				item.EventID, item.DeviceID, item.Metric, written.EventID, written.DeviceID, written.Metric)
		}
	} else {
		t.Errorf("filtered list items = %d, want the one persisted matching event", len(page.Items))
	}
	if detailResponse.Code != http.StatusOK {
		t.Errorf("detail status = %d, want %d; body=%s",
			detailResponse.Code, http.StatusOK, detailResponse.Body.String())
	}
	if detail.EventID != written.EventID || detail.DeviceID != written.DeviceID || detail.Metric != written.Metric {
		t.Errorf("detail event = event %q device %q metric %q, want event %q device %q metric %q",
			detail.EventID, detail.DeviceID, detail.Metric, written.EventID, written.DeviceID, written.Metric)
	}
}

func openEventFixtureDB(t *testing.T) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("event-fixture-%d", atomic.AddUint64(&eventDriverSequence, 1))
	sql.Register(name, &eventFixtureDriver{state: &eventFixtureState{}})
	db, err := sql.Open(name, "")
	if err != nil {
		t.Fatalf("open event fixture database: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

type eventFixtureState struct {
	mu    sync.Mutex
	event *domain.Event
}

type eventFixtureDriver struct {
	state *eventFixtureState
}

func (d *eventFixtureDriver) Open(string) (driver.Conn, error) {
	return &eventFixtureConn{state: d.state}, nil
}

type eventFixtureConn struct {
	state *eventFixtureState
}

func (c *eventFixtureConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepared statements are not supported by the event fixture")
}

func (c *eventFixtureConn) Close() error { return nil }

func (c *eventFixtureConn) Begin() (driver.Tx, error) {
	return nil, errors.New("transactions are not supported by the event fixture")
}

func (c *eventFixtureConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	normalized := strings.Join(strings.Fields(query), " ")
	switch {
	case strings.HasPrefix(normalized, "INSERT INTO event"):
		return c.insertEvent(args)
	case strings.HasPrefix(normalized, "SELECT count(*) FROM event"):
		return c.countEvents(args), nil
	case strings.Contains(normalized, "FROM event WHERE event_id = $1"):
		return c.getEvent(args), nil
	case strings.Contains(normalized, "FROM event WHERE 1=1"):
		return c.listEvents(args), nil
	default:
		return nil, fmt.Errorf("event fixture received unexpected query: %s", normalized)
	}
}

func (c *eventFixtureConn) insertEvent(args []driver.NamedValue) (driver.Rows, error) {
	if len(args) != 10 {
		return nil, fmt.Errorf("insert event arguments = %d, want 10", len(args))
	}
	e := &domain.Event{
		ID:       1,
		EventID:  args[0].Value.(string),
		DeviceID: args[1].Value.(string),
		TS:       args[2].Value.(time.Time),
		Metric:   args[3].Value.(string),
		Value:    args[4].Value.(float64),
		Unit:     args[5].Value.(string),
		DedupKey: args[6].Value.(string),
		RouteKey: args[7].Value.(string),
		Status:   domain.EventStatus(args[8].Value.(string)),
		ParsedAt: args[9].Value.(time.Time),
	}
	c.state.mu.Lock()
	c.state.event = e
	c.state.mu.Unlock()
	return newEventFixtureRows([]string{"id"}, []driver.Value{e.ID}), nil
}

func (c *eventFixtureConn) countEvents(args []driver.NamedValue) driver.Rows {
	e := c.matchingEvent(args)
	var total int64
	if e != nil {
		total = 1
	}
	return newEventFixtureRows([]string{"count"}, []driver.Value{total})
}

func (c *eventFixtureConn) getEvent(args []driver.NamedValue) driver.Rows {
	if len(args) != 1 {
		return newEventFixtureRows(eventFixtureColumns())
	}
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	if c.state.event == nil || c.state.event.EventID != args[0].Value {
		return newEventFixtureRows(eventFixtureColumns())
	}
	return newEventFixtureRows(eventFixtureColumns(), eventFixtureValues(*c.state.event))
}

func (c *eventFixtureConn) listEvents(args []driver.NamedValue) driver.Rows {
	if len(args) < 4 {
		return newEventFixtureRows(eventFixtureColumns())
	}
	e := c.matchingEvent(args[:len(args)-2])
	limit, limitOK := args[len(args)-2].Value.(int64)
	offset, offsetOK := args[len(args)-1].Value.(int64)
	if e == nil || !limitOK || !offsetOK || limit < 1 || offset != 0 {
		return newEventFixtureRows(eventFixtureColumns())
	}
	return newEventFixtureRows(eventFixtureColumns(), eventFixtureValues(*e))
}

func (c *eventFixtureConn) matchingEvent(args []driver.NamedValue) *domain.Event {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	if c.state.event == nil || len(args) != 2 {
		return nil
	}
	if c.state.event.DeviceID != args[0].Value || c.state.event.Metric != args[1].Value {
		return nil
	}
	cp := *c.state.event
	return &cp
}

func eventFixtureColumns() []string {
	return []string{"id", "event_id", "device_id", "ts", "metric", "value", "unit", "dedup_key", "route_key", "status", "parsed_at"}
}

func eventFixtureValues(e domain.Event) []driver.Value {
	return []driver.Value{
		e.ID, e.EventID, e.DeviceID, e.TS, e.Metric, e.Value, e.Unit, e.DedupKey,
		e.RouteKey, string(e.Status), e.ParsedAt,
	}
}

type eventFixtureRows struct {
	columns []string
	values  [][]driver.Value
	next    int
	closed  bool
}

func newEventFixtureRows(columns []string, values ...[]driver.Value) *eventFixtureRows {
	return &eventFixtureRows{columns: columns, values: values}
}

func (r *eventFixtureRows) Columns() []string { return r.columns }

func (r *eventFixtureRows) Close() error {
	r.closed = true
	return nil
}

func (r *eventFixtureRows) Next(dest []driver.Value) error {
	if r.closed || r.next >= len(r.values) {
		return io.EOF
	}
	copy(dest, r.values[r.next])
	r.next++
	return nil
}
