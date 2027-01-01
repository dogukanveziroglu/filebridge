package api

import (
	"net/http"

	"github.com/dogukanveziroglu/filebridge/internal/speed"
	"github.com/dogukanveziroglu/filebridge/internal/wire"
)

func (s *server) speedRoutes() []route {
	return []route{
		{pattern: "GET /v1/speed", status: http.StatusOK, handle: func(*http.Request) (any, error) { return s.Speeds.Speed(), nil }},
		{pattern: "PUT /v1/speed", status: http.StatusOK, handle: s.setSpeed, body: true},
		{pattern: "POST /v1/speed/off", status: http.StatusOK, handle: s.speedOff, body: true},
		{pattern: "POST /v1/speed/on", status: http.StatusOK, handle: func(r *http.Request) (any, error) { return s.Speeds.SpeedOn(r.Context()) }},
		{pattern: "PUT /v1/transfers/{id}/speed", status: http.StatusOK, handle: s.setTransferSpeed, body: true},
	}
}

func (s *server) setSpeed(r *http.Request) (any, error) {
	var n wire.SpeedLimits
	if err := decodeWithoutNull(r, &n); err != nil {
		return nil, err
	}
	return s.Speeds.SetSpeed(r.Context(), n)
}

func (s *server) speedOff(r *http.Request) (any, error) {
	var n wire.SpeedOff
	if err := decodeWithoutNull(r, &n); err != nil {
		return nil, err
	}
	return s.Speeds.SpeedOff(r.Context(), n)
}

func (s *server) setTransferSpeed(r *http.Request) (any, error) {
	var n wire.TransferSpeed
	if err := decodeWithoutNull(r, &n); err != nil {
		return nil, err
	}
	if err := speed.CheckLimit(n.Limit, wire.LeastUp, "limit"); err != nil {
		return nil, err
	}
	t, err := s.Transfers.SetSpeed(r.Context(), r.PathValue("id"), n.Limit)
	return s.transfer(t), err
}
