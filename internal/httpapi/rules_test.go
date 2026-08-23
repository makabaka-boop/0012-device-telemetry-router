package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"device-telemetry-router/internal/domain"
	"device-telemetry-router/internal/router"
	"device-telemetry-router/internal/service"
	"device-telemetry-router/internal/store"
)

// contextRuleStore is an in-memory persistence boundary that rejects work
// after its operation context has been canceled, as database/sql does.
type contextRuleStore struct {
	store.Storer
	rule    domain.RouteRule
	changes []domain.RouteRuleChangeLog
}

func (f *contextRuleStore) GetRule(ctx context.Context, ruleID string) (*domain.RouteRule, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ruleID != f.rule.RuleID {
		return nil, nil
	}
	r := f.rule
	return &r, nil
}

func (f *contextRuleStore) UpdateRule(ctx context.Context, r domain.RouteRule) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.rule = r
	return nil
}

func (f *contextRuleStore) AppendChange(ctx context.Context, c domain.RouteRuleChangeLog) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.changes = append(f.changes, c)
	return nil
}

func (f *contextRuleStore) InTx(ctx context.Context, fn store.TxFunc) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(ctx, f)
}

func (f *contextRuleStore) ChangeLog(ctx context.Context, ruleID string) ([]domain.RouteRuleChangeLog, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if ruleID != f.rule.RuleID {
		return []domain.RouteRuleChangeLog{}, nil
	}
	return append([]domain.RouteRuleChangeLog(nil), f.changes...), nil
}

func TestUpdateRuleRequestContextLifecycle(t *testing.T) {
	initial := domain.RouteRule{
		RuleID:    "rule-1",
		Name:      "before",
		Matcher:   domain.Matcher{Metrics: []string{"temperature"}},
		Topic:     "routes/old",
		Priority:  1,
		Enabled:   true,
		CreatedAt: time.Unix(100, 0).UTC(),
		UpdatedAt: time.Unix(100, 0).UTC(),
	}
	f := &contextRuleStore{rule: initial}
	svc := service.New(f, f, router.New(), 24*time.Hour)
	s := &Server{svc: svc}

	req := httptest.NewRequest(http.MethodPut, "/rules/rule-1", bytes.NewBufferString(`{"name":"after","matcher":{"metrics":["humidity"]},"topic":"routes/new","priority":9,"enabled":true}`))
	req.SetPathValue("rule_id", "rule-1")
	req.Header.Set("Content-Type", "application/json")
	// The real authenticated route supplies this header before the handler.
	req.Header.Set("Authorization", "Bearer valid-test-token")
	rec := httptest.NewRecorder()
	s.handleUpdateRule(rec, req)

	if rec.Code == http.StatusInternalServerError {
		t.Errorf("authenticated update returned HTTP 500: %s", rec.Body.String())
	}
	if rec.Code != http.StatusOK {
		t.Errorf("expected authenticated update to return HTTP 200, got %d", rec.Code)
	}

	var response domain.RouteRule
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err == nil {
		if response.Name != "after" || response.Topic != "routes/new" || response.Priority != 9 {
			t.Errorf("update response has old rule fields: %+v", response)
		}
	} else if rec.Code == http.StatusOK {
		t.Errorf("decode update response: %v", err)
	}

	got, err := svc.GetRule(context.Background(), "rule-1")
	if err != nil {
		t.Fatalf("query updated rule: %v", err)
	}
	if got == nil || got.Name != "after" || got.Topic != "routes/new" || got.Priority != 9 || !got.Enabled {
		t.Errorf("rule query did not show submitted fields: %+v", got)
	}

	changes, err := svc.RuleChanges(context.Background(), "rule-1")
	if err != nil {
		t.Fatalf("query rule changes: %v", err)
	}
	if len(changes) != 1 {
		t.Fatalf("expected one update audit entry, got %d", len(changes))
	}
	if changes[0].Action != domain.ActionUpdate {
		t.Errorf("expected update audit action, got %q", changes[0].Action)
	}
	var after domain.RouteRule
	if err := json.Unmarshal(changes[0].AfterJSON, &after); err != nil {
		t.Fatalf("decode update audit payload: %v", err)
	}
	if after.Name != "after" || after.Topic != "routes/new" || after.Priority != 9 || !after.Enabled {
		t.Errorf("audit entry does not contain submitted fields: %+v", after)
	}
}
