package httpapi

import (
	"net/http"

	"device-telemetry-router/internal/domain"
)

type telemetryReq struct {
	RawText string `json:"raw_text"`
}

func (s *Server) handleTelemetry(w http.ResponseWriter, r *http.Request) {
	req, err := decodeTelemetryRequest(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if err := validateTelemetryRequest(req); err != nil {
		writeError(w, err)
		return
	}

	ctx := operatorContext(r)
	res, err := s.svc.IngestTelemetry(ctx, req.RawText)
	if err != nil {
		writeError(w, err)
		return
	}
	status := http.StatusCreated
	if res.Duplicate {
		status = http.StatusOK
	}
	writeJSON(w, status, res)
}

func decodeTelemetryRequest(r *http.Request) (telemetryReq, error) {
	var req telemetryReq
	if err := decodeJSON(r, &req); err != nil {
		return telemetryReq{}, domain.ErrInvalidField.WithDetails(map[string]any{
			"cause": err.Error(),
		})
	}
	return req, nil
}

func validateTelemetryRequest(req telemetryReq) error {
	if req.RawText == "" {
		return domain.ErrInvalidField.WithDetails(map[string]any{"field": "raw_text"})
	}
	return nil
}
