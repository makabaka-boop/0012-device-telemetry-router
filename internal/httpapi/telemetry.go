package httpapi

import (
	"net/http"

	"device-telemetry-router/internal/domain"
	"device-telemetry-router/internal/service"
)

type telemetryReq struct {
	RawText string `json:"raw_text"`
}

func (s *Server) handleTelemetry(w http.ResponseWriter, r *http.Request) {
	req, err := decodeTelemetryRequest(r)
	if err != nil {
		writeTelemetryError(w, err)
		return
	}
	if err := validateTelemetryRequest(req); err != nil {
		writeTelemetryError(w, err)
		return
	}

	res, err := s.svc.IngestTelemetry(operatorContext(r), req.RawText)
	if err != nil {
		writeTelemetryError(w, err)
		return
	}
	writeTelemetryResponse(w, res)
}

func decodeTelemetryRequest(r *http.Request) (telemetryReq, error) {
	var req telemetryReq
	if err := decodeJSON(r, &req); err != nil {
		return telemetryReq{}, domain.ErrInvalidField.WithDetails(map[string]any{"cause": err.Error()})
	}
	return req, nil
}

func validateTelemetryRequest(req telemetryReq) error {
	if req.RawText == "" {
		return domain.ErrInvalidField.WithDetails(map[string]any{"field": "raw_text"})
	}
	return nil
}

func writeTelemetryResponse(w http.ResponseWriter, res *service.TelemetryResult) {
	status := http.StatusCreated
	if res.Duplicate {
		status = http.StatusOK
	}
	writeJSON(w, status, res)
}

func writeTelemetryError(w http.ResponseWriter, err error) {
	writeError(w, err)
}
