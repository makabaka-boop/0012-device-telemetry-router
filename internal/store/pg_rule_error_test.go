package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"
)

const corruptRuleDriverName = "device-telemetry-router-corrupt-rule"

func init() {
	sql.Register(corruptRuleDriverName, corruptRuleDriver{})
}

type corruptRuleDriver struct{}

func (corruptRuleDriver) Open(string) (driver.Conn, error) {
	return corruptRuleConn{}, nil
}

type corruptRuleConn struct{}

func (corruptRuleConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare is not supported by corrupt rule test driver")
}

func (corruptRuleConn) Close() error { return nil }

func (corruptRuleConn) Begin() (driver.Tx, error) {
	return nil, errors.New("transactions are not supported by corrupt rule test driver")
}

func (corruptRuleConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &corruptRuleRows{}, nil
}

type corruptRuleRows struct {
	returned bool
}

func (*corruptRuleRows) Columns() []string {
	return []string{"id", "rule_id", "name", "matcher", "topic", "priority", "enabled", "deleted_at", "created_at", "updated_at"}
}

func (*corruptRuleRows) Close() error { return nil }

func (r *corruptRuleRows) Next(dest []driver.Value) error {
	if r.returned {
		return io.EOF
	}
	r.returned = true
	now := time.Date(2026, time.August, 24, 12, 0, 0, 0, time.UTC)
	copy(dest, []driver.Value{
		int64(1),
		"rule-corrupt",
		"temperature route",
		[]byte(`"temperature"`),
		"sensors/temperature",
		int64(100),
		true,
		nil,
		now,
		now,
	})
	return nil
}

func TestPGStoreListRulesPropagatesMalformedMatcherError(t *testing.T) {
	db, err := sql.Open(corruptRuleDriverName, "")
	if err != nil {
		t.Fatalf("open local test database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	rules, err := New(db).ListRules(context.Background(), false)
	t.Logf("ListRules returned rules=%+v error=%v", rules, err)
	if err == nil {
		t.Errorf("expected malformed matcher error, got rules %+v", rules)
	}
	var typeErr *json.UnmarshalTypeError
	if !errors.As(err, &typeErr) {
		t.Errorf("expected matcher JSON type error, got %T: %v", err, err)
	}
	if len(rules) != 0 {
		t.Fatalf("expected no rules alongside read error, got %+v", rules)
	}
}
