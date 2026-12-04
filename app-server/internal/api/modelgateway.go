package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/YaomuStudio/YaomuStudio/app-server/internal/domain"
	"github.com/YaomuStudio/YaomuStudio/app-server/internal/service"
)

type modelGatewaySlotRequest struct {
	Slot  string `json:"slot"`
	Force bool   `json:"force"`
}

// handleModelGateway 返回 6 个固定槽位与 flashserver 预载/驻留状态的合并视图。
func (s *Server) handleModelGateway(w http.ResponseWriter, r *http.Request) {
	if s.svc == nil {
		s.writeError(w, r, domain.ErrCoreNotReady)
		return
	}
	writeJSON(w, http.StatusOK, s.svc.ModelGateway(r.Context()))
}

func (s *Server) handleModelGatewayPreload(w http.ResponseWriter, r *http.Request) {
	s.modelGatewayAction(w, r, func(ctx context.Context, req modelGatewaySlotRequest) (service.ModelSlotView, error) {
		return s.svc.PreloadModelSlot(ctx, req.Slot)
	})
}

func (s *Server) handleModelGatewayUnload(w http.ResponseWriter, r *http.Request) {
	s.modelGatewayAction(w, r, func(ctx context.Context, req modelGatewaySlotRequest) (service.ModelSlotView, error) {
		return s.svc.UnloadModelSlot(ctx, req.Slot, req.Force)
	})
}

func (s *Server) modelGatewayAction(w http.ResponseWriter, r *http.Request, fn func(context.Context, modelGatewaySlotRequest) (service.ModelSlotView, error)) {
	if s.svc == nil {
		s.writeError(w, r, domain.ErrCoreNotReady)
		return
	}
	var req modelGatewaySlotRequest
	if _, err := decodeJSON(r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	view, err := fn(r.Context(), req)
	if err != nil {
		if errors.Is(err, service.ErrModelSlotUnknown) {
			err = domain.ErrInvalidRequest
		} else if errors.Is(err, service.ErrModelGatewayUnavailable) {
			err = domain.ErrCoreNotReady
		}
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

type modelGatewaySetModelRequest struct {
	Slot    string `json:"slot"`
	ModelID string `json:"modelId"`
}

// handleModelGatewaySetModel 应用内为某槽位选择模型（modelId 为空表示恢复默认）。
func (s *Server) handleModelGatewaySetModel(w http.ResponseWriter, r *http.Request) {
	if s.svc == nil {
		s.writeError(w, r, domain.ErrCoreNotReady)
		return
	}
	var req modelGatewaySetModelRequest
	if _, err := decodeJSON(r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	view, err := s.svc.SetSlotModel(r.Context(), req.Slot, req.ModelID)
	if err != nil {
		if errors.Is(err, service.ErrModelSlotUnknown) {
			err = domain.ErrInvalidRequest
		} else if errors.Is(err, service.ErrModelGatewayUnavailable) {
			err = domain.ErrCoreNotReady
		}
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}
