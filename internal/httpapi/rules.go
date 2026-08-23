package httpapi

import (
	"context"
	"net/http"

	"device-telemetry-router/internal/domain"
	"device-telemetry-router/internal/service"
)

// ruleWriteContext gives each mutating handler one operation-scoped context.
func ruleWriteContext(r *http.Request) context.Context {
	return operatorContext(r)
}

func (s *Server) handleCreateRule(w http.ResponseWriter, r *http.Request) {
	var in service.RuleInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, domain.ErrInvalidField.WithDetails(map[string]any{"cause": err.Error()}))
		return
	}
	ctx := ruleWriteContext(r)
	rule, err := s.svc.CreateRule(ctx, in)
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
	ctx := ruleWriteContext(r)
	rule, err := s.svc.UpdateRule(ctx, ruleID, in)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rule)
}

func (s *Server) handleDeleteRule(w http.ResponseWriter, r *http.Request) {
	ruleID := r.PathValue("rule_id")
	ctx := ruleWriteContext(r)
	if err := s.svc.DeleteRule(ctx, ruleID); err != nil {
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
	writeJSON(w, http.StatusOK, map[string]any{"items": changes})
}
