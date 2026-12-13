package controller

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

// EnvAgentRuntimeClass names the RuntimeClass every agent pod runs under
// (S-419, plan item 2.6), for example a gVisor ("runsc") or Kata class the
// cluster admin installed. The chart renders it only when
// agent.runtimeClassName is set, so an unset value leaves agent pods
// on the node's default runtime, exactly as before. An operator image that
// predates S-419 never reads it: it reads its env by fixed names.
const EnvAgentRuntimeClass = "SKQUAD_AGENT_RUNTIME_CLASS"

// AgentRuntimeClassFromEnv reads the agent pod RuntimeClass. Empty means
// none (the node default). A value that is not a valid RuntimeClass name is
// an error: main stops the operator rather than run agents outside the
// sandbox the admin asked for.
func AgentRuntimeClassFromEnv(getenv func(string) string) (string, error) {
	name := strings.TrimSpace(getenv(EnvAgentRuntimeClass))
	if name == "" {
		return "", nil
	}
	if err := validateRuntimeClassName(name); err != nil {
		return "", fmt.Errorf("%s: %w", EnvAgentRuntimeClass, err)
	}
	return name, nil
}

// validateRuntimeClassName checks a non-empty RuntimeClass name. The API
// server requires a DNS-1123 subdomain; checking it here turns a typo into
// a clear startup error instead of pods that are never created.
func validateRuntimeClassName(name string) error {
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		return fmt.Errorf("RuntimeClass name %q is not a valid DNS-1123 subdomain: %s", name, strings.Join(errs, "; "))
	}
	return nil
}
