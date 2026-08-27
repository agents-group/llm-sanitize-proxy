package handler

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"go-llm-proxy/internal/auth"
	"go-llm-proxy/internal/config"
	"go-llm-proxy/internal/httputil"
	"go-llm-proxy/internal/sanitize"
)

const maxRequestBody = 50 * 1024 * 1024

// AllowedPaths restricts which OpenAI-compatible endpoints this proxy forwards.
var AllowedPaths = regexp.MustCompile(`^/v1/(chat/completions|completions|embeddings|rerank|images/generations|audio/(transcriptions|translations|speech))$`)

// ProxyHandler is the lightweight OpenAI-compatible reverse proxy with PII
// sanitization. It forwards requests to the configured backend for a model,
// masking sensitive strings in the request before the LLM sees them and
// restoring the originals in the response on a best-effort basis.
type ProxyHandler struct {
	config *config.ConfigStore
	client *http.Client
	rules  []sanitize.Rule // compiled once per config load
}

// NewProxyHandler builds a proxy handler and pre-compiles configured rules.
func NewProxyHandler(cs *config.ConfigStore) *ProxyHandler {
	h := &ProxyHandler{config: cs, client: httputil.NewHTTPClient()}
	h.recompile()
	return h
}

func (p *ProxyHandler) recompile() {
	cfg := p.config.Get()
	var rules []sanitize.Rule
	if cfg.Sanitize.Enabled {
		for _, r := range cfg.Sanitize.Rules {
			re, err := regexp.Compile(r.Pattern)
			if err != nil {
				slog.Warn("sanitize: skipping invalid rule", "name", r.Name, "error", err)
				continue
			}
			rules = append(rules, sanitize.Rule{Name: r.Name, Pattern: re, PatternStr: r.Pattern, Replace: r.Replace})
		}
	}
	p.rules = rules
	slog.Info("sanitize rules", "enabled", cfg.Sanitize.Enabled, "count", len(rules))
}

// ReloadRules recompiles sanitize rules after a config reload.
func (p *ProxyHandler) ReloadRules() {
	p.recompile()
}

func (p *ProxyHandler) sanitizeEnabled() bool {
	return len(p.rules) > 0
}

// ServeHTTP handles the OpenAI passthrough.
func (p *ProxyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httputil.WriteError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	cleanPath := strings.TrimSuffix(r.URL.Path, "/")
	if !AllowedPaths.MatchString(cleanPath) {
		httputil.WriteError(w, http.StatusNotFound, "unsupported endpoint")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	body, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if err != nil {
		httputil.WriteError(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}

	modelName := extractModelName(body)
	if modelName == "" {
		httputil.WriteError(w, http.StatusBadRequest, "missing model field in request")
		return
	}

	cfg := p.config.Get()
	model := config.FindModel(cfg, modelName)
	if model == nil {
		httputil.WriteError(w, http.StatusNotFound, "unknown model")
		return
	}

	key := auth.KeyFromContext(r.Context())
	if !auth.KeyAllowsModel(key, modelName) {
		httputil.WriteError(w, http.StatusForbidden, "not authorized for requested model")
		return
	}

	backends := cfg.EffectiveBackends(model)
	if len(backends) == 0 {
		httputil.WriteError(w, http.StatusBadGateway, "model has no backend")
		return
	}
	// Single-backend selection (first replica). Weighted LB is out of scope for
	// the lightweight fork.
	be := backends[0]

	// Rewrite model name if the backend expects a different ID.
	relPath := strings.TrimPrefix(cleanPath, "/v1")
	upstreamURL := strings.TrimRight(be.URL, "/") + relPath
	if model.Model != "" && model.Model != modelName {
		body = rewriteModelName(body, model.Model)
	}

	// Mask sensitive strings before the request reaches the LLM.
	smap := sanitize.NewMap()
	if p.sanitizeEnabled() {
		masked := maskBody(p.rules, smap, body)
		if masked != nil {
			body = masked
		}
	}

	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, upstreamURL, bytes.NewReader(body))
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "failed to create upstream request")
		return
	}
	// Copy a minimal, safe header set.
	if ct := r.Header.Get("Content-Type"); ct != "" {
		upReq.Header.Set("Content-Type", ct)
	}
	if xr := r.Header.Get("X-Request-ID"); xr != "" {
		upReq.Header.Set("X-Request-ID", xr)
	}
	if be.APIKey != "" {
		upReq.Header.Set("Authorization", "Bearer "+be.APIKey)
	}

	resp, err := p.client.Do(upReq)
	if err != nil {
		slog.Error("upstream request failed", "model", modelName, "error", err)
		httputil.WriteError(w, http.StatusBadGateway, "upstream request failed")
		return
	}
	defer resp.Body.Close()

	isStream := strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream")

	copyResponseHeaders(w, resp)

	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(errBody)
		return
	}

	if isStream {
		p.streamResponse(w, resp, smap)
		return
	}
	p.bufferResponse(w, resp, smap)
}

// streamResponse forwards an SSE stream chunk-by-chunk, carrying a tail buffer
// so a masked stand-in split across chunks is still restored.
func (p *ProxyHandler) streamResponse(w http.ResponseWriter, resp *http.Response, smap *sanitize.Map) {
	flusher, canFlush := w.(http.Flusher)
	w.WriteHeader(resp.StatusCode)

	// Carry a tail sized to the longest stand-in we might need to re-join.
	const tailKeep = 128
	var carry []byte
	buf := make([]byte, 4096)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if p.sanitizeEnabled() {
				joined := append(carry, chunk...)
				// Restore first, then re-split around a possible tail.
				restored := []byte(smap.Restore(string(joined)))
				safe := len(restored)
				carry = nil
				if safe > tailKeep {
					keep := safe - tailKeep
					_, _ = w.Write(restored[:keep])
					if canFlush {
						flusher.Flush()
					}
					carry = append(carry, restored[keep:]...)
				} else {
					carry = append(carry, restored...)
				}
			} else {
				_, _ = w.Write(chunk)
				if canFlush {
					flusher.Flush()
				}
			}
		}
		if readErr != nil {
			break
		}
	}
	// Flush any residual carry.
	if p.sanitizeEnabled() && len(carry) > 0 {
		_, _ = w.Write([]byte(smap.Restore(string(carry))))
		if canFlush {
			flusher.Flush()
		}
	}
}

// bufferResponse restores the originals in a full non-streaming response body.
func (p *ProxyHandler) bufferResponse(w http.ResponseWriter, resp *http.Response, smap *sanitize.Map) {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 100*1024*1024))
	if p.sanitizeEnabled() {
		body = []byte(smap.Restore(string(body)))
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

func extractModelName(body []byte) string {
	var probe map[string]any
	if err := json.Unmarshal(body, &probe); err != nil {
		return ""
	}
	if m, ok := probe["model"].(string); ok {
		return m
	}
	return ""
}

// rewriteModelName replaces the "model" string field in a JSON body.
func rewriteModelName(body []byte, newModel string) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	m["model"] = newModel
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

// maskBody applies rules to the request body. Chat Completions content strings
// and stringified tool-call arguments are masked; unknown shapes fall through
// unchanged.
func maskBody(rules []sanitize.Rule, smap *sanitize.Map, body []byte) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	maskValue(rules, smap, m)
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

// maskValue walks a decoded JSON value masking every string it encounters.
// This is deliberately simple: any string matching a rule anywhere in the
// request is masked, including tool-call arguments (which is desired for agent
// workflows carrying secrets).
func maskValue(rules []sanitize.Rule, smap *sanitize.Map, v any) {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if s, ok := child.(string); ok {
				t[k] = smap.Mask(rules, s)
			} else {
				maskValue(rules, smap, child)
			}
		}
	case []any:
		for i, child := range t {
			if s, ok := child.(string); ok {
				t[i] = smap.Mask(rules, s)
			} else {
				maskValue(rules, smap, child)
			}
		}
	}
}

// copyResponseHeaders copies a minimal set of upstream headers downstream.
func copyResponseHeaders(w http.ResponseWriter, resp *http.Response) {
	for _, h := range []string{"Content-Type", "X-Request-ID", "Openai-Processing-Ms", "Openai-Model", "Request-Id"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
}
