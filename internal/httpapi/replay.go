package httpapi

import (
	"net/http"
	"strconv"

	"device-telemetry-router/internal/service"
)

type replayRequest struct {
	EventID string
}

func replayRequestFrom(r *http.Request) replayRequest {
	return replayRequest{EventID: r.PathValue("event_id")}
}

type replayResponse struct {
	EventID       string   `json:"event_id"`
	MatchedRules  []string `json:"matched_rules"`
	CreatedRules  []string `json:"created_rules"`
	ReplayedCount int      `json:"replayed_count"`
}

func replayResponseFrom(result *service.ReplayResult) replayResponse {
	return replayResponse{
		EventID:       result.EventID,
		MatchedRules:  append([]string(nil), result.MatchedRules...),
		CreatedRules:  append([]string(nil), result.CreatedRules...),
		ReplayedCount: result.ReplayedCount,
	}
}

func (s *Server) handleListDeliveries(w http.ResponseWriter, r *http.Request) {
	eventID := r.PathValue("event_id")
	deliveries, err := s.svc.ListDeliveries(r.Context(), eventID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": deliveries})
}

func (s *Server) handleReplayEvent(w http.ResponseWriter, r *http.Request) {
	request := replayRequestFrom(r)
	result, err := s.svc.ReplayEvent(operatorContext(r), request.EventID)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, replayResponseFrom(result))
}

func (s *Server) handleListAudit(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := s.svc.ListAudit(r.Context(), limit)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
