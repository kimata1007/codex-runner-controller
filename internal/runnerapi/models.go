package runnerapi

import (
	"context"
	"net/http"
	"time"

	"github.com/kimata1007/codex-runner-controller/internal/agent"
	"github.com/labstack/echo/v4"
)

func (h *Handler) listModels(c echo.Context) error {
	c.Response().Header().Set("Cache-Control", "no-store")
	if h.models == nil {
		return writeError(c, http.StatusServiceUnavailable, "model catalog is unavailable")
	}
	ctx, cancel := context.WithTimeout(c.Request().Context(), 5*time.Second)
	defer cancel()
	models, err := h.models.ListModels(ctx)
	if err != nil {
		return writeOperationalError(c, http.StatusBadGateway, "failed to list Codex models", "model_list", err)
	}
	if h.defaultModel != "" {
		found := false
		for i := range models {
			models[i].IsDefault = models[i].ID == h.defaultModel
			found = found || models[i].IsDefault
		}
		if !found {
			models = append([]agent.Model{{ID: h.defaultModel, DisplayName: h.defaultModel, IsDefault: true}}, models...)
		}
	}
	return writeJSON(c, http.StatusOK, models)
}
