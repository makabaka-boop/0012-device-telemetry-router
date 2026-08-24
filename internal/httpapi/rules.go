package httpapi

import (
	"encoding/json"
	"net/http"
	"time"

	"device-telemetry-router/internal/domain"
	"device-telemetry-router/internal/service"
)

type ruleChangeResponse struct {
	ID         int64           `json:"id"`
	RuleID     string          `json:"rule_id"`
	Action     string          `json:"action"`
	BeforeJSON json.RawMessage `json:"before_json,omitempty"`
	AfterJSON  json.RawMessage `json:"after_json,omitempty"`
	Operator   string          `json:"operator"`
	ChangedAt  time.Time       `json:"changed_at"`
}

func ruleChangeResponses(changes []domain.RouteRuleChangeLog) []ruleChangeResponse {
	items := make([]ruleChangeResponse, 0, len(changes))
	for _, change := range changes {
		item := ruleChangeResponse{
			ID:        change.ID,
			RuleID:    change.RuleID,
			Action:    string(change.Action),
			Operator:  change.Operator,
			ChangedAt: change.ChangedAt,
		}
		if len(change.BeforeJSON) != 0 {
			item.BeforeJSON = json.RawMessage(append([]byte(nil), change.BeforeJSON...))
		}
		if len(change.AfterJSON) != 0 {
			item.AfterJSON = json.RawMessage(append([]byte(nil), change.AfterJSON...))
		}
		items = append(items, item)
	}
	return items
}

func (s *Server) handleCreateRule(w http.ResponseWriter, r *http.Request) {
	var in service.RuleInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, domain.ErrInvalidField.WithDetails(map[string]any{"cause": err.Error()}))
		return
	}
	rule, err := s.svc.CreateRule(operatorContext(r), in)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, rule)
}

func (s *Server) handleListRules(w http.ResponseWriter, r *http.Request) {
	rules, err := s.svc.ListRules(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": rules})
}

func (s *Server) handleGetRule(w http.ResponseWriter, r *http.Request) {
	rule, err := s.svc.GetRule(r.Context(), r.PathValue("rule_id"))
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rule)
}

func (s *Server) handleUpdateRule(w http.ResponseWriter, r *http.Request) {
	ruleID := r.PathValue("rule_id")
	var in service.RuleInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, domain.ErrInvalidField.WithDetails(map[string]any{"cause": err.Error()}))
		return
	}
	rule, err := s.svc.UpdateRule(operatorContext(r), ruleID, in)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rule)
}

func (s *Server) handleDeleteRule(w http.ResponseWriter, r *http.Request) {
	ruleID := r.PathValue("rule_id")
	if err := s.svc.DeleteRule(operatorContext(r), ruleID); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"rule_id": ruleID, "deleted": "true"})
}

func (s *Server) handleRuleChanges(w http.ResponseWriter, r *http.Request) {
	ruleID := r.PathValue("rule_id")
	changes, err := s.svc.RuleChanges(r.Context(), ruleID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": ruleChangeResponses(changes)})
}
