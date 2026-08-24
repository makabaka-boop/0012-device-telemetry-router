package service

import (
	"context"

	"device-telemetry-router/internal/domain"
)

// ReplayEvent re-dispatches an existing event through currently-enabled
// rules, producing fresh pending delivery records. It is idempotent with
// respect to the event (new records are only created for rules that match and
// for which no undispatched record is already pending).
func (s *Service) ReplayEvent(ctx context.Context, eventID string) (*ReplayResult, error) {
	event, err := s.loadReplayEvent(ctx, eventID)
	if err != nil {
		return nil, err
	}

	matched, err := s.matchReplayRules(ctx, event)
	if err != nil {
		return nil, err
	}

	pending, err := s.pendingReplayRules(ctx, eventID)
	if err != nil {
		return nil, err
	}

	created, err := s.createReplayDeliveries(ctx, eventID, matched, pending)
	if err != nil {
		return nil, err
	}

	return newReplayResult(eventID, matched, created), nil
}

func (s *Service) loadReplayEvent(ctx context.Context, eventID string) (*domain.Event, error) {
	event, err := s.store.GetEvent(ctx, eventID)
	if err != nil {
		return nil, err
	}
	return event, nil
}

func (s *Service) matchReplayRules(ctx context.Context, event *domain.Event) ([]domain.RouteRule, error) {
	rules, err := s.store.ListRules(ctx, false)
	if err != nil {
		return nil, err
	}
	return s.router.Match(*event, rules), nil
}

func (s *Service) pendingReplayRules(ctx context.Context, eventID string) (map[string]bool, error) {
	existing, err := s.store.ListDeliveriesByEvent(ctx, eventID)
	if err != nil {
		return nil, err
	}
	pending := map[string]bool{}
	for _, d := range existing {
		if d.Status == domain.DeliveryPending || d.Status == domain.DeliveryFailed {
			pending[d.RuleID] = true
		}
	}
	return pending, nil
}

func (s *Service) createReplayDeliveries(
	ctx context.Context,
	eventID string,
	matched []domain.RouteRule,
	pending map[string]bool,
) ([]string, error) {
	now := s.now().UTC()
	created := make([]string, 0, len(matched))
	for _, rule := range matched {
		if pending[rule.RuleID] {
			continue
		}
		if err := s.store.CreateDelivery(ctx, domain.DeliveryRecord{
			EventID:     eventID,
			RuleID:      rule.RuleID,
			Topic:       rule.Topic,
			Status:      domain.DeliveryPending,
			Attempts:    0,
			NextRetryAt: &now,
		}); err != nil {
			return nil, err
		}
		created = append(created, rule.RuleID)
	}
	return created, nil
}

func newReplayResult(eventID string, matched []domain.RouteRule, created []string) *ReplayResult {
	matchedIDs := make([]string, 0, len(matched))
	for _, rule := range matched {
		matchedIDs = append(matchedIDs, rule.RuleID)
	}
	return &ReplayResult{
		EventID:       eventID,
		MatchedRules:  matchedIDs,
		CreatedRules:  created,
		ReplayedCount: len(created),
	}
}

// ReplayResult reports the outcome of an event replay.
type ReplayResult struct {
	EventID       string   `json:"event_id"`
	MatchedRules  []string `json:"matched_rules"`
	CreatedRules  []string `json:"created_rules"`
	ReplayedCount int      `json:"replayed_count"`
}

// ListDeliveries returns all delivery records for an event.
func (s *Service) ListDeliveries(ctx context.Context, eventID string) ([]domain.DeliveryRecord, error) {
	if _, err := s.GetEvent(ctx, eventID); err != nil {
		return nil, err
	}
	return s.store.ListDeliveriesByEvent(ctx, eventID)
}
