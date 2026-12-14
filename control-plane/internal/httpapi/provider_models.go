// S-125 — live provider model listing for the AI Model registration
// dropdown. The control-plane proxies the provider's OpenAI-compatible
// GET {base_url}/models server-side so the registered credential never
// reaches the browser; the UI only sees the sorted model names.
//
// Trust model: base_url and api_key_ref are admin-registered provider
// fields (same trust level as the LiteLLM admin client) and this endpoint
// is platform-admin-only, so the outbound request is not user-controlled.

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// providerModelsTimeout bounds the upstream call per the S-125 contract
// (~10s). Provider /models is cheap; a slower answer is treated as
// unavailable so the dialog never hangs.
const providerModelsTimeout = 10 * time.Second

// providerModelsClient is the shared upstream client. Package-level so
// tests can shrink the timeout without waiting ten seconds.
var providerModelsClient = &http.Client{Timeout: providerModelsTimeout}

// errProviderAuth marks an upstream credential rejection (401/403). The
// handler maps it to a distinct error code so the UI can hint "check the
// provider's API key" rather than a generic failure.
var errProviderAuth = errors.New("provider rejected the registered credential")

// errProviderUnreachable is a transport failure other than a timeout
// (S-429: the dashboard health check tells it apart from a non-2xx).
var errProviderUnreachable = errors.New("provider is unreachable")

// fetchProviderModels calls GET {baseURL}/models with the provider's
// registered key and returns the sorted, deduped model ids. Empty
// apiKey omits the credential header (local providers such as ollama
// often need no credential). S-155: callers resolve the Secret-backed
// key first; this takes the live value.
//
// S-180 follow-up: the request shape is kind-aware. Anthropic requires
// `x-api-key` plus `anthropic-version` — a Bearer-only request gets
// HTTP 400 "anthropic-version: header is required" (verified against
// api.anthropic.com). Every other kind keeps the OpenAI-compatible
// Bearer auth. The Anthropic model-list JSON ({data:[{id,...}]}) parses
// with the same OpenAI-shape parser.
func fetchProviderModels(ctx context.Context, client *http.Client, baseURL, apiKey, kind string) ([]string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmed == "" {
		return nil, errors.New("provider has no base_url configured")
	}
	// Anthropic's model list lives at /v1/models. skquad stores Anthropic
	// bases WITHOUT the /v1 (the LiteLLM gateway appends it itself — a
	// stored /v1 doubles to /v1/v1 on the chat path, Jean Claude incident
	// 2026-12-14), so the probe must add it back. Bases that already end
	// in /v1 are tolerated as-is (legacy registrations).
	if strings.EqualFold(strings.TrimSpace(kind), "anthropic") && !strings.HasSuffix(trimmed, "/v1") {
		trimmed += "/v1"
	}
	endpoint, err := url.Parse(trimmed + "/models")
	if err != nil || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.Host == "" {
		return nil, errors.New("provider base_url must be an absolute http/https URL")
	}
	// #nosec G704 -- endpoint is built from the admin-registered provider
	// base_url; not attacker-controlled. Callers are platform-admin routes
	// and the dashboard health check (S-429), which passes the stored
	// provider as is: no part of the URL comes from the request.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, errors.New("could not build provider model-list request")
	}
	if strings.EqualFold(strings.TrimSpace(kind), "anthropic") {
		if key := strings.TrimSpace(apiKey); key != "" {
			req.Header.Set("x-api-key", key)
		}
		req.Header.Set("anthropic-version", "2023-06-01")
	} else if key := strings.TrimSpace(apiKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("Accept", "application/json")

	// #nosec G704 -- URL is built from the admin-registered provider base_url;
	// no attacker-controlled component reaches this request, from the admin
	// routes or the dashboard health check (same trust model as the LiteLLM
	// admin client).
	resp, err := client.Do(req)
	if err != nil {
		return nil, mapProviderTransportError(err)
	}
	defer resp.Body.Close()
	// 1 MiB cap: a model list is small; anything larger is junk and must
	// not balloon the control-plane's memory.
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, errors.New("could not read provider model-list response")
	}
	if err := providerModelsStatusError(resp); err != nil {
		return nil, err
	}
	return parseProviderModelIDs(body)
}

// mapProviderTransportError translates a transport failure from the
// provider call into the sentinel the handler maps. Extracted from
// fetchProviderModels for cognitive complexity (S-126 / S3776).
func mapProviderTransportError(err error) error {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return context.DeadlineExceeded
	}
	return errProviderUnreachable
}

// providerModelsStatusError maps non-2xx provider responses to the
// sentinel errors the handler distinguishes (auth rejection vs generic).
// Extracted from fetchProviderModels (S-126 / S3776).
func providerModelsStatusError(resp *http.Response) error {
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return errProviderAuth
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return providerStatusError{code: resp.StatusCode}
	}
	return nil
}

// providerStatusError is a non-2xx, non-auth answer. It carries the status
// code only: the reason phrase is the provider's text (S-429: the
// dashboard shows this to every signed-in user).
type providerStatusError struct{ code int }

func (e providerStatusError) Error() string {
	return fmt.Sprintf("provider returned HTTP %d", e.code)
}

// parseProviderModelIDs parses the OpenAI-format model list and returns
// the sorted, deduped ids. Extracted from fetchProviderModels
// (S-126 / S3776).
func parseProviderModelIDs(body []byte) ([]string, error) {
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, errors.New("provider model-list response was not valid OpenAI-format JSON")
	}
	seen := make(map[string]bool, len(out.Data))
	models := make([]string, 0, len(out.Data))
	for _, entry := range out.Data {
		id := strings.TrimSpace(entry.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		models = append(models, id)
	}
	sort.Strings(models)
	return models, nil
}

// listAIProviderModels handles GET /api/v1/registry/ai-providers/{providerID}/models.
// Admin-only (it exercises the provider credential). Maps upstream
// failures onto clear error codes: provider_auth (401/403 upstream),
// provider_timeout, provider_error. The UI falls back to free-text input
// on any failure so registration is never blocked.
func (s *Server) listAIProviderModels(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	provider, err := s.store.GetAIProvider(r.Context(), chi.URLParam(r, "providerID"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), providerModelsTimeout)
	defer cancel()
	// S-155: the stored ref points at a managed Secret; resolve the live
	// key before calling the provider.
	apiKey, err := s.resolveProviderKey(ctx, provider)
	if err != nil {
		writeError(w, http.StatusBadGateway, "provider_key_resolve_failed", "could not resolve the provider's stored API key")
		return
	}
	models, err := fetchProviderModels(ctx, providerModelsClient, provider.BaseURL, apiKey, provider.Kind)
	if err != nil {
		switch {
		case errors.Is(err, errProviderAuth):
			writeError(w, http.StatusBadGateway, "provider_auth", "provider rejected the registered credential — check the provider's API key")
		case errors.Is(err, context.DeadlineExceeded):
			writeError(w, http.StatusGatewayTimeout, "provider_timeout", "provider model list request timed out")
		default:
			writeError(w, http.StatusBadGateway, "provider_error", err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"provider_id": provider.ID,
		"models":      models,
	})
}
