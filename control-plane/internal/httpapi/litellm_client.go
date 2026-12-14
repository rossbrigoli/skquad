package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type liteLLMGatewayClient struct {
	baseURL   string
	masterKey string
	client    *http.Client
}

// newLiteLLMGatewayClient builds the admin client for the LiteLLM gateway.
// The base URL is server configuration (SKQUAD_LLM_GATEWAY_URL /
// SKQUAD_LITELLM_ADMIN_URL) supplied by the platform admin — never
// per-request user input — and it is validated here so a typo or a
// scheme-injection in config fails at startup instead of turning the
// control plane into an open proxy.
func newLiteLLMGatewayClient(baseURL, masterKey string) (*liteLLMGatewayClient, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("litellm: gateway admin URL %q must be an absolute http/https URL", baseURL)
	}
	return &liteLLMGatewayClient{
		baseURL:   strings.TrimRight(baseURL, "/"),
		masterKey: strings.TrimSpace(masterKey),
		client:    &http.Client{Timeout: 30 * time.Second},
	}, nil
}

func (c *liteLLMGatewayClient) ProvisionAgentKey(ctx context.Context, req GatewayKeyRequest) (string, string, error) {
	metadata := map[string]string{
		"skquad_agent_id": req.AgentID,
		"skquad_squad_id": req.SquadID,
	}
	if req.FallbackModel != "" {
		// Observability: which model this key is supposed to fail over to
		// (ADR-0010 D6). The router config below is what enforces it.
		metadata["skquad_fallback_model"] = req.FallbackModel
	}
	body := map[string]any{
		"models":    req.Models,
		"metadata":  metadata,
		"key_alias": fmt.Sprintf("skquad-agent-%s", req.AgentID),
	}
	if rs := d7RouterSettings(req.PrimaryModel, req.FallbackModel); rs != nil {
		body["router_settings"] = rs
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return "", "", fmt.Errorf("litellm: marshal key request: %w", err)
	}
	// #nosec G704 -- c.baseURL is validated admin-supplied config, not user input
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/key/generate", bytes.NewReader(payload))
	if err != nil {
		return "", "", fmt.Errorf("litellm: build key request: %w", err)
	}
	httpReq.Header.Set(hdrAuthorization, bearerAuthPrefix+c.masterKey)
	httpReq.Header.Set(hdrContentType, contentTypeJSON)

	// #nosec G704 -- URL is the validated admin-configured gateway base + fixed
	// path; no user-controlled component reaches this request.
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return "", "", fmt.Errorf("litellm: generate key: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("litellm: generate key: %s: %s", resp.Status, gatewayResponseSnippet(resp.Body))
	}

	var out struct {
		Key   string `json:"key"`
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", "", fmt.Errorf("litellm: decode key response: %w", err)
	}
	if strings.TrimSpace(out.Key) == "" {
		return "", "", fmt.Errorf("litellm: key response did not include key")
	}
	if strings.TrimSpace(out.Token) == "" {
		return "", "", fmt.Errorf("litellm: key response did not include token")
	}
	return out.Key, out.Token, nil
}

// FindKeyByAlias returns the token (sha256 hash) of the gateway virtual key
// carrying the given alias, or found=false when no such key exists.
//
// This exists so provisioning can be made idempotent against LiteLLM's
// unique-key-alias constraint (S-129): when the control plane's identity
// row has lost the token (status "none") but the gateway still holds the
// agent's key, the sync path adopts the existing key instead of failing
// /key/generate with "alias already exists".
func (c *liteLLMGatewayClient) FindKeyByAlias(ctx context.Context, alias string) (string, bool, error) {
	if strings.TrimSpace(alias) == "" {
		return "", false, nil
	}
	q := url.Values{}
	q.Set("key_alias", alias)
	q.Set("return_full_object", "true")
	// #nosec G704 -- c.baseURL is validated admin-supplied config, not user input
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/key/list?"+q.Encode(), nil)
	if err != nil {
		return "", false, fmt.Errorf("litellm: build key list request: %w", err)
	}
	httpReq.Header.Set(hdrAuthorization, bearerAuthPrefix+c.masterKey)

	// #nosec G704 -- URL is the validated admin-configured gateway base + fixed
	// path; no user-controlled component reaches this request.
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return "", false, fmt.Errorf("litellm: list keys: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", false, fmt.Errorf("litellm: list keys: %s: %s", resp.Status, gatewayResponseSnippet(resp.Body))
	}
	var out struct {
		Keys []struct {
			Token    string `json:"token"`
			KeyAlias string `json:"key_alias"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", false, fmt.Errorf("litellm: decode key list: %w", err)
	}
	for _, k := range out.Keys {
		if k.KeyAlias == alias && strings.TrimSpace(k.Token) != "" {
			return k.Token, true, nil
		}
	}
	return "", false, nil
}

// UpdateAgentKey rotates the model allow-list and fallback/router
// configuration of an existing virtual key, identified by its token (the
// sha256 hash LiteLLM returned at generation).
func (c *liteLLMGatewayClient) UpdateAgentKey(ctx context.Context, token string, req GatewayKeyRequest) error {
	if strings.TrimSpace(token) == "" {
		return fmt.Errorf("litellm: update key requires a token")
	}
	if req.Models == nil {
		req.Models = []string{}
	}
	body := map[string]any{
		"key":    token,
		"models": req.Models,
	}
	// Always send router_settings so a removed fallback clears the old
	// fallbacks mapping instead of leaving it live on the key.
	body["router_settings"] = d7RouterSettings(req.PrimaryModel, req.FallbackModel)
	return c.postKeyAdmin(ctx, "/key/update", body, "update key")
}

// d7RouterSettings compiles the ADR-0010 D7 failure-class policy into the
// per-key router_settings LiteLLM accepts on /key/generate and
// /key/update. Verified against litellm.types.router.UpdateRouterConfig
// (fallbacks, retry_policy) and the proxy's key→router settings
// precedence (key > team > global).
//
// Expressible:
//   - transport errors / 5xx / timeouts / 429-after-retries → generic
//     `fallbacks` fire after the retry_policy budget for that class is
//     exhausted, which is exactly "429 after retries + backoff".
//   - upstream 401/403 → AuthenticationErrorRetries=0 means no pointless
//     retry with the same dead credential; the generic fallback still fires
//     so the agent keeps working on the fallback model. The loud alert is
//     emitted by the gateway's metering callback (llm.upstream_auth_alert).
//
// NOT expressible in LiteLLM's API (accepted gap, see WP3 report):
//   - 400-class exclusion: generic `fallbacks` fire on every exception
//     class; there is no way to exclude BadRequestError/context-length
//     errors from the fallback attempt itself. The closest faithful
//     equivalent is BadRequestErrorRetries=0 — the bad request is not
//     retried, but the fallback deployment is still tried once. A smaller-
//     context fallback on a context-length error therefore still happens.
func d7RouterSettings(primary, fallback string) map[string]any {
	fallbacks := []map[string][]string{}
	if primary != "" && fallback != "" {
		fallbacks = append(fallbacks, map[string][]string{primary: {fallback}})
	}
	return map[string]any{
		// Always present so a removed fallback clears the old mapping
		// instead of leaving it live on the key.
		"fallbacks": fallbacks,
		"retry_policy": map[string]any{
			// D7: 400-class errors are not retryable — a different attempt
			// cannot fix a malformed/oversized prompt.
			"BadRequestErrorRetries": 0,
			// Upstream auth failure: retrying the same dead key is pointless.
			"AuthenticationErrorRetries": 0,
			// Transient classes: retry with backoff, then fall back.
			"RateLimitErrorRetries":          2,
			"TimeoutErrorRetries":            2,
			"InternalServerErrorRetries":     2,
			"ServiceUnavailableErrorRetries": 2,
		},
	}
}

// RevokeAgentKey deletes the virtual key identified by its token.
//
// S-222: LiteLLM's /key/delete takes the tokens in a "keys" list — a
// bare {"key": token} body is rejected 422 ("At least one of 'keys' or
// 'key_aliases' must be provided"), which made every squad/agent delete
// fail with 502. A 404 from the gateway means the key is already gone
// there — the desired end state — so revoke is idempotent and returns
// nil for it; only genuine failures (connection error, 422, 5xx) are
// returned as errors.
func (c *liteLLMGatewayClient) RevokeAgentKey(ctx context.Context, token string) error {
	if strings.TrimSpace(token) == "" {
		return fmt.Errorf("litellm: revoke key requires a token")
	}
	status, err := c.postKeyAdminStatus(ctx, "/key/delete", map[string]any{"keys": []string{token}}, "delete key")
	if status == http.StatusNotFound {
		// Key already absent at the gateway: idempotent success.
		return nil
	}
	return err
}

func (c *liteLLMGatewayClient) postKeyAdmin(ctx context.Context, path string, body map[string]any, op string) error {
	_, err := c.postKeyAdminStatus(ctx, path, body, op)
	return err
}

// postKeyAdminStatus posts a key-admin request and returns the HTTP
// status alongside the error so callers can distinguish not-found (an
// idempotent no-op for revoke, S-222) from genuine gateway failures.
func (c *liteLLMGatewayClient) postKeyAdminStatus(ctx context.Context, path string, body map[string]any, op string) (int, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, fmt.Errorf("litellm: marshal %s request: %w", op, err)
	}
	// #nosec G704 -- c.baseURL is validated admin-supplied config, not user input
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(payload))
	if err != nil {
		return 0, fmt.Errorf("litellm: build %s request: %w", op, err)
	}
	httpReq.Header.Set(hdrAuthorization, bearerAuthPrefix+c.masterKey)
	httpReq.Header.Set(hdrContentType, contentTypeJSON)

	// #nosec G704 -- URL is the validated admin-configured gateway base + fixed
	// path; no user-controlled component reaches this request.
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return 0, fmt.Errorf("litellm: %s: %w", op, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("litellm: %s: %s: %s", op, resp.Status, gatewayResponseSnippet(resp.Body))
	}
	return resp.StatusCode, nil
}

func gatewayResponseSnippet(r io.Reader) string {
	body, err := io.ReadAll(io.LimitReader(r, 2048))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(body))
}

// ---------------------------------------------------------------------------
// Model deployment surface (S-GWREG)
//
// Registers/updates/deletes LiteLLM model deployments (the gateway's
// model_list entries persisted in its DB). The registration shape was
// verified live against the gateway: POST /model/new with
// {"model_name": ..., "litellm_params": {"model": "<prefix>/<name>",
// "api_base": ..., "api_key": ...}}. The gateway never sees skquad's
// registry — it only knows deployments — so this stays transparent to
// users, exactly like the virtual-key surface above.
// ---------------------------------------------------------------------------

// GatewayModelSpec describes one LiteLLM model deployment to register.
type GatewayModelSpec struct {
	// ModelName is the litellm model_name — identical to the skquad
	// ai_models.model_name so agent keys' allow-list entries resolve.
	ModelName string
	// LitellmModel is litellm_params.model, i.e. "<provider-prefix>/<model_name>".
	LitellmModel string
	// APIBase is litellm_params.api_base (provider base_url). Empty → omitted.
	APIBase string
	// APIKey is litellm_params.api_key (resolved provider key). Empty:
	// omitted on create (keyless providers such as local ollama), sent
	// as "" on update so a cleared key replaces the stored one.
	APIKey string
	// Fingerprint is gatewayDeploymentFingerprint of LitellmModel,
	// APIBase and APIKey: what this deployment carries, never the key
	// itself. It is persisted on the ai_models row so reconcile and the
	// provider sync can see a rotation or endpoint change that has not
	// reached the deployment (/model/info redacts api_key).
	Fingerprint string
	// SupportsVision (S-200) is written into the deployment's model_info
	// so the gateway can gate image content parts per model. It mirrors
	// ai_models.supports_vision.
	SupportsVision bool
}

// GatewayModelDeployment is one entry of the gateway's /model/info list.
// LitellmModel and APIBase come from its litellm_params and tell
// same-name deployments apart (pickGatewayDeployment).
type GatewayModelDeployment struct {
	ModelName    string
	DeploymentID string
	LitellmModel string
	APIBase      string
}

// modelParamsBody builds litellm_params. On update the key is always
// sent: LiteLLM's /model/update merges litellm_params and keeps the
// stored value for an absent field, so leaving out an empty key would
// keep serving a key the admin cleared (S-430). An empty string
// replaces it, and LiteLLM treats an empty key as no key.
func (c *liteLLMGatewayClient) modelParamsBody(spec GatewayModelSpec, update bool) map[string]any {
	params := map[string]any{"model": spec.LitellmModel}
	if strings.TrimSpace(spec.APIBase) != "" {
		params["api_base"] = spec.APIBase
	}
	if key := strings.TrimSpace(spec.APIKey); key != "" || update {
		params["api_key"] = spec.APIKey
	}
	return params
}

// modelInfoBody builds the litellm model_info block carried on every
// deployment (S-200). The gateway's vision gate reads supports_vision
// from here; keeping it always-present means the flag survives re-provision.
// modelInfoBody builds the litellm model_info block carried on every
// deployment (S-200). The gateway's vision gate reads supports_vision
// from here; keeping it always-present means the flag survives
// re-provision.
//
// NOTE (S-303): the key fingerprint is NOT stored here. LiteLLM only
// persists KNOWN model_info fields and silently drops unknown ones
// (verified live: a custom skquad_key_fp round-trips through the fake
// but never appears in the real gateway's /model/info or DB). The
// fingerprint therefore lives in skquad's own ai_models row
// (gateway_key_fingerprint), which reconcile compares against the
// provider's current key.
func (c *liteLLMGatewayClient) modelInfoBody(spec GatewayModelSpec) map[string]any {
	return map[string]any{"supports_vision": spec.SupportsVision}
}

// DeployModel registers a new model deployment via POST /model/new and
// returns the gateway-side deployment id (model_info.id). Errors are
// wrapped with a response snippet; the provider key is never included
// in the error text beyond what litellm itself echoes (it does not).
func (c *liteLLMGatewayClient) DeployModel(ctx context.Context, spec GatewayModelSpec) (string, error) {
	body := map[string]any{
		"model_name":     spec.ModelName,
		"litellm_params": c.modelParamsBody(spec, false),
		"model_info":     c.modelInfoBody(spec),
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return "", fmt.Errorf("litellm: marshal model deploy request: %w", err)
	}
	// #nosec G704 -- c.baseURL is validated admin-supplied config, not user input
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/model/new", bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("litellm: build model deploy request: %w", err)
	}
	httpReq.Header.Set(hdrAuthorization, bearerAuthPrefix+c.masterKey)
	httpReq.Header.Set(hdrContentType, contentTypeJSON)
	// #nosec G704 -- URL is the validated admin-configured gateway base + fixed
	// path; no user-controlled component reaches this request.
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("litellm: model deploy: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("litellm: model deploy: %s: %s", resp.Status, gatewayResponseSnippet(resp.Body))
	}
	var out struct {
		ModelInfo struct {
			ID string `json:"id"`
		} `json:"model_info"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("litellm: decode model deploy response: %w", err)
	}
	return strings.TrimSpace(out.ModelInfo.ID), nil
}

// UpdateModelDeployment updates an existing deployment (identified by
// its model_info.id) with the spec's model_name + litellm_params via
// POST /model/update.
func (c *liteLLMGatewayClient) UpdateModelDeployment(ctx context.Context, deploymentID string, spec GatewayModelSpec) error {
	if strings.TrimSpace(deploymentID) == "" {
		return fmt.Errorf("litellm: model update requires a deployment id")
	}
	// The deployment is identified by model_info.id, NOT a top-level
	// "id". Verified live against the real gateway: a top-level "id"
	// (with no model_info.id) is ignored and LiteLLM returns
	// 400 "Authentication Error, model not found". The generic
	// /model/update docs show a top-level "id", but this gateway keys
	// the lookup on model_info.id — so we set it there. (S-303)
	info := c.modelInfoBody(spec)
	info["id"] = deploymentID
	body := map[string]any{
		"model_name":     spec.ModelName,
		"litellm_params": c.modelParamsBody(spec, true),
		"model_info":     info,
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("litellm: marshal model update request: %w", err)
	}
	// #nosec G704 -- c.baseURL is validated admin-supplied config, not user input
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/model/update", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("litellm: build model update request: %w", err)
	}
	httpReq.Header.Set(hdrAuthorization, bearerAuthPrefix+c.masterKey)
	httpReq.Header.Set(hdrContentType, contentTypeJSON)
	// #nosec G704 -- URL is the validated admin-configured gateway base + fixed
	// path; no user-controlled component reaches this request.
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("litellm: model update: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("litellm: model update: %s: %s", resp.Status, gatewayResponseSnippet(resp.Body))
	}
	return nil
}

// DeleteModelDeployment removes a deployment by id via POST /model/delete.
func (c *liteLLMGatewayClient) DeleteModelDeployment(ctx context.Context, deploymentID string) error {
	if strings.TrimSpace(deploymentID) == "" {
		return fmt.Errorf("litellm: model delete requires a deployment id")
	}
	body := map[string]any{"id": deploymentID}
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("litellm: marshal model delete request: %w", err)
	}
	// #nosec G704 -- c.baseURL is validated admin-supplied config, not user input
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/model/delete", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("litellm: build model delete request: %w", err)
	}
	httpReq.Header.Set(hdrAuthorization, bearerAuthPrefix+c.masterKey)
	httpReq.Header.Set(hdrContentType, contentTypeJSON)
	// #nosec G704 -- URL is the validated admin-configured gateway base + fixed
	// path; no user-controlled component reaches this request.
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return fmt.Errorf("litellm: model delete: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("litellm: model delete: %s: %s", resp.Status, gatewayResponseSnippet(resp.Body))
	}
	return nil
}

// ListModelDeployments returns every model deployment the gateway knows
// via GET /model/info (model_name + model_info.id per entry).
func (c *liteLLMGatewayClient) ListModelDeployments(ctx context.Context) ([]GatewayModelDeployment, error) {
	// #nosec G704 -- c.baseURL is validated admin-supplied config, not user input
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/model/info", nil)
	if err != nil {
		return nil, fmt.Errorf("litellm: build model info request: %w", err)
	}
	httpReq.Header.Set(hdrAuthorization, bearerAuthPrefix+c.masterKey)
	// #nosec G704 -- URL is the validated admin-configured gateway base + fixed
	// path; no user-controlled component reaches this request.
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("litellm: model info: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("litellm: model info: %s: %s", resp.Status, gatewayResponseSnippet(resp.Body))
	}
	var out struct {
		Data []struct {
			ModelName     string `json:"model_name"`
			LitellmParams struct {
				Model   string `json:"model"`
				APIBase string `json:"api_base"`
			} `json:"litellm_params"`
			ModelInfo struct {
				ID string `json:"id"`
			} `json:"model_info"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("litellm: decode model info: %w", err)
	}
	deployments := make([]GatewayModelDeployment, 0, len(out.Data))
	for _, d := range out.Data {
		deployments = append(deployments, GatewayModelDeployment{
			ModelName:    d.ModelName,
			DeploymentID: d.ModelInfo.ID,
			LitellmModel: d.LitellmParams.Model,
			APIBase:      d.LitellmParams.APIBase,
		})
	}
	return deployments, nil
}
