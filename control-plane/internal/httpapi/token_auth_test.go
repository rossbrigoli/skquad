package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/skquad-ai/skquad/control-plane/internal/config"
	"github.com/skquad-ai/skquad/control-plane/internal/domain"
	"github.com/skquad-ai/skquad/control-plane/internal/kube"
	"github.com/skquad-ai/skquad/control-plane/internal/storage"
)

const tokenAdmin = "system:serviceaccount:skquad-system:skquad-admin"

// consoleToken is an unsigned JWT with a future exp; the fake reviewer
// decides what it is worth.
func consoleToken(audience, id string) string {
	payload := fmt.Sprintf(`{"exp":%d,"aud":[%q],"jti":%q}`, time.Now().Add(time.Hour).Unix(), audience, id)
	return "e30." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".sig"
}

type consoleReviewer struct {
	username string
	err      error
}

func (c consoleReviewer) Review(_ context.Context, _ string, audiences []string) (kube.TokenReviewStatus, error) {
	if c.err != nil {
		return kube.TokenReviewStatus{}, c.err
	}
	if c.username == "" {
		return kube.TokenReviewStatus{}, nil
	}
	return kube.TokenReviewStatus{Authenticated: true, Username: c.username, Audiences: audiences}, nil
}

func tokenModeConfig() *config.Config {
	return &config.Config{
		AuthMode:          config.AuthToken,
		TokenAuthAudience: config.DefaultTokenAuthAudience,
		TokenAuthAdmins:   []string{tokenAdmin},
	}
}

func getMe(h http.Handler, bearer string, header http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	for k, v := range header {
		req.Header[k] = v
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	// A remote caller: token mode has no loopback rule.
	req.RemoteAddr = "10.0.0.9:40000"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestTokenAuthAdmitsListedServiceAccount(t *testing.T) {
	store := storage.NewMemoryStore()
	h := newTestServer(tokenModeConfig(), store, serverDeps{tokenReviewer: consoleReviewer{username: tokenAdmin}})
	token := consoleToken(config.DefaultTokenAuthAudience, "a")

	var ids []string
	for range 2 {
		rec := getMe(h, token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
		}
		var me domain.User
		if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil {
			t.Fatal(err)
		}
		if me.Role != domain.RolePlatformAdmin || me.Name != "skquad-system/skquad-admin" {
			t.Fatalf("principal = %+v", me)
		}
		ids = append(ids, me.ID)
	}
	if ids[0] != ids[1] {
		t.Fatalf("a second sign-in made a new user: %v", ids)
	}

	// The allow list wins over an in-app demotion.
	if err := store.SetUserRole(context.Background(), ids[0], domain.RoleUser); err != nil {
		t.Fatal(err)
	}
	var me domain.User
	if err := json.Unmarshal(getMe(h, token, nil).Body.Bytes(), &me); err != nil || me.Role != domain.RolePlatformAdmin {
		t.Fatalf("role after demotion = %q, err %v", me.Role, err)
	}
}

func TestTokenAuthRefuses(t *testing.T) {
	good := consoleToken(config.DefaultTokenAuthAudience, "a")
	admin := consoleReviewer{username: tokenAdmin}
	cases := []struct {
		name     string
		reviewer consoleReviewer
		bearer   string
		header   http.Header
		want     int
	}{
		{"no token", admin, "", nil, http.StatusUnauthorized},
		{"not a JWT", admin, "opaque", nil, http.StatusUnauthorized},
		{"wrong audience", admin, consoleToken("https://kubernetes.default.svc", "a"), nil, http.StatusUnauthorized},
		{"rejected by TokenReview", consoleReviewer{}, good, nil, http.StatusUnauthorized},
		{"ServiceAccount not listed", consoleReviewer{username: "system:serviceaccount:skquad-system:other"}, good, nil, http.StatusForbidden},
		{"not a ServiceAccount", consoleReviewer{username: "kubernetes-admin"}, good, nil, http.StatusForbidden},
		{"agent header", admin, good, http.Header{http.CanonicalHeaderKey(agentIDHeader): {"agent-1"}}, http.StatusUnauthorized},
		{"TokenReview error", consoleReviewer{err: errors.New("down")}, good, nil, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestServer(tokenModeConfig(), storage.NewMemoryStore(), serverDeps{tokenReviewer: tc.reviewer})
			if rec := getMe(h, tc.bearer, tc.header); rec.Code != tc.want {
				t.Fatalf("status = %d, want %d, body %s", rec.Code, tc.want, rec.Body)
			}
		})
	}
}

func TestTokenAuthOnlyInTokenMode(t *testing.T) {
	if resolveTokenAuth(&config.Config{AuthMode: config.AuthDev}, serverDeps{}) != nil {
		t.Fatal("dev mode built a console authenticator")
	}
}
