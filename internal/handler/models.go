package handler

import (
	"io"
	"net/http"
	"strings"

	"go-llm-proxy/internal/config"
	"go-llm-proxy/internal/httputil"
)

// ModelsHandler proxies GET /v1/models to the upstream so the client sees the
// upstream model list verbatim.
type ModelsHandler struct {
	config *config.ConfigStore
	client *http.Client
}

func NewModelsHandler(cs *config.ConfigStore) *ModelsHandler {
	return &ModelsHandler{config: cs, client: httputil.NewHTTPClient()}
}

// ServeHTTP proxies /v1/models to the upstream of the first configured model.
func (h *ModelsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	cfg := h.config.Get()
	if len(cfg.Models) == 0 {
		httputil.WriteError(w, http.StatusNotFound, "no models configured")
		return
	}
	model := &cfg.Models[0]
	backends := cfg.EffectiveBackends(model)
	if len(backends) == 0 {
		httputil.WriteError(w, http.StatusBadGateway, "model has no backend")
		return
	}
	be := backends[0]

	upstream := strings.TrimRight(be.URL, "/") + "/models"
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstream, nil)
	if err != nil {
		httputil.WriteError(w, http.StatusBadGateway, "failed to build upstream request")
		return
	}
	if be.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+be.APIKey)
	}

	resp, err := h.client.Do(req)
	if err != nil {
		httputil.WriteError(w, http.StatusBadGateway, "upstream request failed")
		return
	}
	defer resp.Body.Close()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 10*1024*1024))
}

// Healthz writes a minimal liveness response.
func Healthz(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}
