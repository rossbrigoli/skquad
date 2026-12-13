package config

// S-359 (ADR-0021 release N): settings for the control plane's internal
// listener (workload identity via projected ServiceAccount tokens and
// TokenReview) and its dedicated metrics listener.

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

const (
	// DefaultInternalAddr is the internal listener (/healthz,
	// /internal/v1/*) for workload callers.
	DefaultInternalAddr = ":8081"
	// DefaultMetricsAddr is the Prometheus scrape listener (/metrics).
	DefaultMetricsAddr = ":9091"

	// WorkloadRoleGateway is the tool gateway's role on the internal
	// listener (policy, credentials, confirmation, resource-usage).
	WorkloadRoleGateway = "gateway"
	// WorkloadRoleDrift is the terminal drift runner's role. Its routes
	// keep their static bearer for now (ADR-0021 §2); the role exists so
	// the drift runner can move to a ServiceAccount token later without
	// a config format change.
	WorkloadRoleDrift = "drift"

	serviceAccountUsernamePrefix = "system:serviceaccount:"
)

// workloadRoles is the closed role vocabulary.
var workloadRoles = map[string]bool{WorkloadRoleGateway: true, WorkloadRoleDrift: true}

var (
	dnsLabel     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	dnsSubdomain = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
)

// ParseWorkloadRoles parses SKQUAD_INTERNAL_WORKLOAD_ROLES: a comma-
// separated list of "<username>=<role>" pairs, e.g.
//
//	system:serviceaccount:skquad-system:skquad-tool-gateway=gateway
//
// Each username must be an exact ServiceAccount username
// (system:serviceaccount:<namespace>:<name>); wildcards, groups and
// duplicates are rejected, and roles must be "gateway" or "drift". An
// empty value yields an empty map (every workload caller is then 403).
func ParseWorkloadRoles(raw string) (map[string]string, error) {
	out := map[string]string{}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return out, nil
	}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		user, role, ok := strings.Cut(entry, "=")
		user, role = strings.TrimSpace(user), strings.TrimSpace(role)
		if !ok || user == "" || role == "" {
			return nil, fmt.Errorf("config: SKQUAD_INTERNAL_WORKLOAD_ROLES: entry %q must be <serviceaccount username>=<role>", entry)
		}
		if err := validateServiceAccountUsername(user); err != nil {
			return nil, fmt.Errorf("config: SKQUAD_INTERNAL_WORKLOAD_ROLES: %w", err)
		}
		if !workloadRoles[role] {
			return nil, fmt.Errorf("config: SKQUAD_INTERNAL_WORKLOAD_ROLES: unknown role %q for %q (want %q or %q)",
				role, user, WorkloadRoleGateway, WorkloadRoleDrift)
		}
		if _, dup := out[user]; dup {
			return nil, fmt.Errorf("config: SKQUAD_INTERNAL_WORKLOAD_ROLES: %q is listed more than once", user)
		}
		out[user] = role
	}
	return out, nil
}

// validateServiceAccountUsername accepts only
// system:serviceaccount:<namespace>:<name> with a DNS-1123 label
// namespace and a DNS-1123 subdomain name. "*" or any other pattern is
// never valid, so a map entry can only ever match one identity.
func validateServiceAccountUsername(user string) error {
	if strings.Contains(user, "*") {
		return fmt.Errorf("%q: wildcards are not allowed", user)
	}
	rest, ok := strings.CutPrefix(user, serviceAccountUsernamePrefix)
	if !ok {
		return fmt.Errorf("%q is not a ServiceAccount username (want %s<namespace>:<name>)", user, serviceAccountUsernamePrefix)
	}
	ns, name, ok := strings.Cut(rest, ":")
	if !ok || !dnsLabel.MatchString(ns) || !dnsSubdomain.MatchString(name) {
		return fmt.Errorf("%q is not a ServiceAccount username (want %s<namespace>:<name>)", user, serviceAccountUsernamePrefix)
	}
	if name == "default" {
		// Every pod in the namespace that names no ServiceAccount runs
		// as it: mapping it would give all of them the role.
		return fmt.Errorf("%q is a namespace's default ServiceAccount, which every pod that names none runs as; map a dedicated ServiceAccount", user)
	}
	return nil
}

// kubeAPIServerAudiences are the well-known kube-apiserver token
// audiences (upstream default, k3s, rke2). A projected token for one of
// them also works against the Kubernetes API.
var kubeAPIServerAudiences = []string{
	"https://kubernetes.default.svc",
	"https://kubernetes.default.svc.cluster.local",
	"kubernetes.default.svc",
	"kubernetes.default.svc.cluster.local",
	"k3s",
	"rke2",
}

// validateInternalAudience fails startup when SKQUAD_INTERNAL_AUDIENCE is
// a kube-apiserver audience: the internal callers' tokens must be useless
// against the Kubernetes API (ADR-0021 §2). A custom --api-audiences
// value cannot be detected here; keep the audience unique to the install.
func (c *Config) validateInternalAudience() error {
	aud := strings.ToLower(strings.TrimSuffix(c.InternalAudience, "/"))
	for _, k := range kubeAPIServerAudiences {
		if aud == k {
			return fmt.Errorf("config: SKQUAD_INTERNAL_AUDIENCE %q is a kube-apiserver audience; use one unique to this install (e.g. <api-server>.<namespace>.svc/internal)", c.InternalAudience)
		}
	}
	return nil
}

// WorkloadRolesString renders a role map in the env format (sorted), for
// logs. Usernames are not secret.
func WorkloadRolesString(roles map[string]string) string {
	users := make([]string, 0, len(roles))
	for u := range roles {
		users = append(users, u)
	}
	sort.Strings(users)
	parts := make([]string, 0, len(users))
	for _, u := range users {
		parts = append(parts, u+"="+roles[u])
	}
	return strings.Join(parts, ",")
}

// validateListeners fails startup when two listeners share an address.
func (c *Config) validateListeners() error {
	seen := map[string]string{}
	for _, l := range []struct{ name, addr string }{
		{"SKQUAD_ADDR", c.Addr},
		{"SKQUAD_INTERNAL_ADDR", c.InternalAddr},
		{"SKQUAD_METRICS_ADDR", c.MetricsAddr},
	} {
		addr := strings.TrimSpace(l.addr)
		if addr == "" {
			return fmt.Errorf("config: %s must not be empty", l.name)
		}
		if other, dup := seen[addr]; dup {
			return fmt.Errorf("config: %s and %s must use different addresses (both %q)", other, l.name, addr)
		}
		seen[addr] = l.name
	}
	return nil
}
