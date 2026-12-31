package agent

import (
	"context"
	"net/http"

	"github.com/labstack/echo/v4"
)

// Model is an entry in the Codex App Server picker.
type Model struct {
	ID          string `json:"model"`
	DisplayName string `json:"displayName"`
	IsDefault   bool   `json:"isDefault"`
}

type ModelCatalog interface {
	ListModels(context.Context) ([]Model, error)
}

func (s *Session) ListModels(ctx context.Context) ([]Model, error) {
	models := []Model{}
	var cursor string
	for {
		var page struct {
			Data       []Model `json:"data"`
			NextCursor string  `json:"nextCursor"`
		}
		params := struct {
			Cursor string `json:"cursor,omitempty"`
		}{Cursor: cursor}
		if err := s.client.Call(ctx, "model/list", params, &page); err != nil {
			return nil, err
		}
		models = append(models, page.Data...)
		if page.NextCursor == "" {
			return models, nil
		}
		cursor = page.NextCursor
	}
}

func (s *HTTPServer) listModels(c echo.Context) error {
	catalog, ok := s.session.(ModelCatalog)
	if !ok {
		return writeError(c, http.StatusServiceUnavailable, "model catalog is unavailable")
	}
	models, err := catalog.ListModels(c.Request().Context())
	if err != nil {
		return writeAgentOperationalError(c, http.StatusBadGateway, "failed to list Codex models", "model_list", err)
	}
	return writeJSON(c, http.StatusOK, models)
}
