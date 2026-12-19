// Token auth mode (ADR-0032): sign-in with a Kubernetes ServiceAccount
// token, for installs without an identity provider.
//
// The caller presents a token bound to cfg.TokenAuthAudience (for example
// from `kubectl create token`). The control plane validates it with a
// TokenReview and admits only the usernames in cfg.TokenAuthAdmins, as
// platform admins. Caching and rate limiting are those of the internal
// listener's workload authenticator, on a separate instance.
package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/skquad-ai/skquad/control-plane/internal/config"
	"github.com/skquad-ai/skquad/control-plane/internal/domain"
	"github.com/skquad-ai/skquad/control-plane/internal/kube"
	"github.com/skquad-ai/skquad/control-plane/internal/metrics"
)

// tokenAuthIssuer marks users who signed in with a ServiceAccount token.
// It cannot collide with an OIDC issuer, which is a URL.
const tokenAuthIssuer = "kubernetes"

var tokenAuthRejectLog = &rejectLogLimiter{interval: 10 * time.Second}

// resolveTokenAuth builds the console authenticator; nil outside token
// mode. An injected reviewer (tests) wins. If the TokenReview client cannot
// be built, every sign-in fails closed with 503.
func resolveTokenAuth(cfg *config.Config, deps serverDeps) *workloadAuthenticator {
	if cfg == nil || cfg.AuthMode != config.AuthToken {
		return nil
	}
	reviewer := deps.tokenReviewer
	if reviewer == nil {
		client, err := kube.NewTokenReviewClient(cfg)
		if err != nil {
			slog.Error("token auth: cannot build the TokenReview client; sign-in failing closed (503)", "error", err)
			reviewer = failingReviewer{err: err}
		} else {
			reviewer = client
		}
	}
	a := newWorkloadAuthenticator(reviewer, cfg.TokenAuthAudience, deps.workloadNow)
	a.surface = "console sign-in"
	a.reviews = metrics.ConsoleTokenReviews
	return a
}

// serveTokenAuth authenticates a ServiceAccount token and serves the
// request. As in dev mode, a request with agent credentials is never
// treated as a person.
func (s *Server) serveTokenAuth(w http.ResponseWriter, r *http.Request, next http.Handler) {
	if s.tokenAuth == nil {
		writeError(w, http.StatusInternalServerError, "internal", "token authentication is not configured")
		return
	}
	isAgent, err := s.presentsAgentCredentials(r)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "credentials_check_unavailable", "could not check the request credentials")
		return
	}
	if isAgent {
		writeError(w, http.StatusUnauthorized, "agent_credentials_not_accepted",
			"agent credentials are not accepted on this route; agents use /api/v1/agents/me")
		return
	}
	username, err := s.tokenAuth.authenticate(r.Context(), remoteIP(r), bearerToken(strings.TrimSpace(r.Header.Get("Authorization"))))
	switch {
	case errors.Is(err, errWorkloadUnavailable):
		writeError(w, http.StatusServiceUnavailable, "token_review_unavailable", "token review is unavailable, try again")
		return
	case err != nil:
		writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid ServiceAccount token")
		return
	}
	namespace, name, ok := config.SplitServiceAccountUsername(username)
	if !ok || !slices.Contains(s.cfg.TokenAuthAdmins, username) {
		if suppressed, logNow := tokenAuthRejectLog.allow(time.Now()); logNow {
			slog.Warn("token auth: ServiceAccount is not a console admin", "serviceaccount", username, "suppressed_since_last", suppressed)
		}
		writeError(w, http.StatusForbidden, "forbidden", "this ServiceAccount may not sign in")
		return
	}
	user, err := s.tokenPrincipal(r, username, namespace, name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to load authenticated principal")
		return
	}
	next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, user)))
}

// tokenPrincipal loads the user for an allow-listed ServiceAccount. The
// allow list is the source of the role, so a user on it is platform admin
// even if the role was changed in the app.
func (s *Server) tokenPrincipal(r *http.Request, username, namespace, name string) (*domain.User, error) {
	user, err := s.store.UpsertUser(r.Context(), &domain.User{
		OIDCIssuer:  tokenAuthIssuer,
		OIDCSubject: username,
		Email:       name + "@" + namespace + ".serviceaccount.local",
		Name:        namespace + "/" + name,
		Role:        domain.RolePlatformAdmin,
	})
	if err != nil {
		return nil, err
	}
	s.ensureDefaultBudget(r, user.ID)
	if user.Role != domain.RolePlatformAdmin {
		if err := s.store.SetUserRole(r.Context(), user.ID, domain.RolePlatformAdmin); err != nil {
			return nil, err
		}
		user.Role = domain.RolePlatformAdmin
	}
	s.noteUserSeen(r.Context(), user.ID)
	return user, nil
}
