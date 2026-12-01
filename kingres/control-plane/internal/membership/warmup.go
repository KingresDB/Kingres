// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"context"
	"net/http"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/wire"
)

// WarmupServer is the server side of the internal calls of Warm-up (internal/warmup/local.Server). The leader read the switches before it
// called; the server keeps no copy of them.
type WarmupServer interface {
	Inspect(ctx context.Context, req wire.WarmInspectRequest) wire.WarmInspectResponse
	Slice(ctx context.Context, req wire.WarmSliceRequest) wire.WarmSliceResponse
	Stop(req wire.WarmStopRequest)
	Install(ctx context.Context, req wire.WarmInstallRequest) wire.WarmInstallResponse
	MemoryStage(ctx context.Context, req wire.MemoryStageRequest) (wire.MemoryStageResponse, error)
	StopAutoPrewarm(ctx context.Context, req wire.AutoPrewarmStopRequest) wire.AutoPrewarmStopResponse
}

// handleWarmupCall answers POST /warmup/inspect, /warmup/slice and /warmup/stop (all leader-only, see internalapi.Calls).
func (r *Receiver) handleWarmupCall(ctx context.Context, key string, body []byte) (any, bool, error) {
	switch key {
	case "POST /warmup/inspect", "POST /warmup/slice", "POST /warmup/stop", "POST /warmup/install", "POST /memory/stage", "POST /warmup/autoprewarm/stop":
	default:
		return nil, false, nil
	}
	w := r.M.Warmup
	if w == nil {
		return nil, true, &internalapi.CallError{Status: http.StatusNotImplemented, Code: "not_available", Message: "this server cannot warm tables"}
	}
	switch key {
	case "POST /warmup/inspect":
		req, err := decode[wire.WarmInspectRequest](body)
		if err != nil {
			return nil, true, err
		}
		return w.Inspect(ctx, req), true, nil
	case "POST /warmup/slice":
		req, err := decode[wire.WarmSliceRequest](body)
		if err != nil {
			return nil, true, err
		}
		return w.Slice(ctx, req), true, nil
	case "POST /warmup/install":
		req, err := decode[wire.WarmInstallRequest](body)
		if err != nil {
			return nil, true, err
		}
		return w.Install(ctx, req), true, nil
	case "POST /warmup/autoprewarm/stop":
		req, err := decode[wire.AutoPrewarmStopRequest](body)
		if err != nil {
			return nil, true, err
		}
		return w.StopAutoPrewarm(ctx, req), true, nil
	case "POST /memory/stage":
		req, err := decode[wire.MemoryStageRequest](body)
		if err != nil {
			return nil, true, err
		}
		out, err := w.MemoryStage(ctx, req)
		if err != nil {
			return nil, true, err
		}
		return out, true, nil
	default:
		req, err := decode[wire.WarmStopRequest](body)
		if err != nil {
			return nil, true, err
		}
		w.Stop(req)
		return wire.Empty{}, true, nil
	}
}

// WarmInspect asks a server to inspect its instances (the leader calls it; a call of this server to itself goes through the same path).
func (m *Manager) WarmInspect(ctx context.Context, server string, req wire.WarmInspectRequest) (wire.WarmInspectResponse, error) {
	var out wire.WarmInspectResponse
	err := m.do(ctx, server, "POST", "/warmup/inspect", req, &out)
	return out, err
}

// WarmSlice asks a server to work one slice on one of its instances.
func (m *Manager) WarmSlice(ctx context.Context, server string, req wire.WarmSliceRequest) (wire.WarmSliceResponse, error) {
	var out wire.WarmSliceResponse
	err := m.do(ctx, server, "POST", "/warmup/slice", req, &out)
	return out, err
}

// WarmStop tells a server to end the slices of a token before their next chunk.
func (m *Manager) WarmStop(ctx context.Context, server string, req wire.WarmStopRequest) error {
	return m.do(ctx, server, "POST", "/warmup/stop", req, &wire.Empty{})
}

// WarmInstall asks a server for a phase of the install of the extensions of Warm-up.
func (m *Manager) WarmInstall(ctx context.Context, server string, req wire.WarmInstallRequest) (wire.WarmInstallResponse, error) {
	var out wire.WarmInstallResponse
	err := m.do(ctx, server, "POST", "/warmup/install", req, &out)
	return out, err
}

// MemoryStage asks a server to stage (or to revert) the memory of its instances.
func (m *Manager) MemoryStage(ctx context.Context, server string, req wire.MemoryStageRequest) (wire.MemoryStageResponse, error) {
	var out wire.MemoryStageResponse
	err := m.do(ctx, server, "POST", "/memory/stage", req, &out)
	return out, err
}

// WarmStopAutoPrewarm asks a server to end the load of the automatic prewarm of its instances.
func (m *Manager) WarmStopAutoPrewarm(ctx context.Context, server string, req wire.AutoPrewarmStopRequest) (wire.AutoPrewarmStopResponse, error) {
	var out wire.AutoPrewarmStopResponse
	err := m.do(ctx, server, "POST", "/warmup/autoprewarm/stop", req, &out)
	return out, err
}
