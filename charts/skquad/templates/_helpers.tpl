{{- define "skquad.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := include "skquad.name" . -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{- define "skquad.labels" -}}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" }}
app.kubernetes.io/name: {{ include "skquad.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{- define "skquad.selectorLabels" -}}
app.kubernetes.io/name: {{ include "skquad.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "skquad.operatorName" -}}
{{- printf "%s-operator" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.operatorImage" -}}
{{- printf "%s:%s" .Values.image.operator.repository (.Values.image.operator.tag | default .Chart.AppVersion) -}}
{{- end -}}

{{- define "skquad.apiServerName" -}}
{{- printf "%s-api-server" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- /* S-359 (ADR-0021 release N): ClusterIP Service fronting the api-server's
     internal listener (:8081). */ -}}
{{- define "skquad.apiServerInternalName" -}}
{{- printf "%s-internal" (include "skquad.apiServerName" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- /* S-359: the audience internal callers' projected ServiceAccount tokens
     carry and the CP passes to TokenReview. Unique per install; the
     kube-apiserver does not accept it, so the token is useless against
     the Kubernetes API. */ -}}
{{- define "skquad.internalAudience" -}}
{{- $aud := .Values.apiServer.internalApi.audience | default (printf "%s.%s.svc/internal" (include "skquad.apiServerName" .) .Release.Namespace) -}}
{{- if has (lower (trimSuffix "/" $aud)) (list "https://kubernetes.default.svc" "https://kubernetes.default.svc.cluster.local" "kubernetes.default.svc" "kubernetes.default.svc.cluster.local" "k3s" "rke2") -}}
{{- fail (printf "apiServer.internalApi.audience %q is a kube-apiserver audience: the gateway's projected token would then also work against the Kubernetes API. Use an audience unique to this install (default <api-server>.<namespace>.svc/internal)" $aud) -}}
{{- end -}}
{{- $aud -}}
{{- end -}}

{{- /* S-359: cluster-scoped name of the api-server's TokenReview ClusterRole
     and ClusterRoleBinding. ':' cannot appear in a namespace name, so the
     name is unique per (namespace, api-server name) pair. No trunc: RBAC
     names may be up to 253 characters. */ -}}
{{- define "skquad.apiServerTokenReviewName" -}}
{{- printf "%s:%s-tokenreview" .Release.Namespace (include "skquad.apiServerName" .) -}}
{{- end -}}

{{- /* S-359: in-cluster URL of the api-server's internal listener. */ -}}
{{- define "skquad.apiServerInternalUrl" -}}
{{- printf "http://%s.%s.svc.cluster.local:%d" (include "skquad.apiServerInternalName" .) .Release.Namespace (int .Values.apiServer.internalApi.port) -}}
{{- end -}}

{{- /* S-359: the tool gateway's own ServiceAccount (no RBAC; it exists only
     so the gateway can carry a projected token for the CP). */ -}}
{{- define "skquad.toolGatewayServiceAccountName" -}}
{{- $name := .Values.toolGateway.serviceAccount.name | default (include "skquad.toolGatewayName" .) -}}
{{- /* The CP maps this ServiceAccount to the gateway role. A ServiceAccount
     other pods run as would hand them that role: `default` (every pod that
     names none) or another component's own account. */ -}}
{{- if has $name (list "default" (include "skquad.apiServerName" .) (include "skquad.operatorName" .) (include "skquad.k8sMcpName" .)) -}}
{{- fail (printf "toolGateway.serviceAccount.name %q is shared with other pods (default, or another component's ServiceAccount); it would grant them the CP gateway role. Use a ServiceAccount only the tool gateway runs as" $name) -}}
{{- end -}}
{{- $name -}}
{{- end -}}

{{- /* S-359: exact ServiceAccount username → role map for the CP's internal
     listener (SKQUAD_INTERNAL_WORKLOAD_ROLES). Renders the gateway's SA
     (when the gateway is enabled) plus apiServer.internalApi.extraWorkloadRoles.
     No wildcards: the CP rejects them at startup, and so does this render. */ -}}
{{- define "skquad.internalWorkloadRoles" -}}
{{- $entries := list -}}
{{- if .Values.toolGateway.enabled -}}
{{- $entries = append $entries (printf "system:serviceaccount:%s:%s=gateway" .Release.Namespace (include "skquad.toolGatewayServiceAccountName" .)) -}}
{{- end -}}
{{- range .Values.apiServer.internalApi.extraWorkloadRoles -}}
{{- if or (not .username) (contains "*" .username) (not (hasPrefix "system:serviceaccount:" .username)) -}}
{{- fail (printf "apiServer.internalApi.extraWorkloadRoles: %q must be an exact system:serviceaccount:<namespace>:<name> username (no wildcards)" (.username | default "")) -}}
{{- end -}}
{{- if hasSuffix ":default" .username -}}
{{- fail (printf "apiServer.internalApi.extraWorkloadRoles: %q is a namespace's default ServiceAccount, which every pod that names none runs as" .username) -}}
{{- end -}}
{{- if not (has .role (list "gateway" "drift")) -}}
{{- fail (printf "apiServer.internalApi.extraWorkloadRoles: role %q for %s must be gateway or drift" (.role | default "") .username) -}}
{{- end -}}
{{- $entries = append $entries (printf "%s=%s" .username .role) -}}
{{- end -}}
{{- join "," $entries -}}
{{- end -}}

{{- define "skquad.apiServerImage" -}}
{{- printf "%s:%s" .Values.image.apiServer.repository (.Values.image.apiServer.tag | default .Chart.AppVersion) -}}
{{- end -}}

{{- define "skquad.llmGatewayName" -}}
{{- printf "%s-llm-gateway" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.llmGatewayImage" -}}
{{- printf "%s:%s" .Values.image.llmGateway.repository (.Values.image.llmGateway.tag | default .Chart.AppVersion) -}}
{{- end -}}

{{- define "skquad.llmGatewayMasterKeySecretName" -}}
{{- if .Values.llmGateway.masterKeySecret.name -}}
{{- .Values.llmGateway.masterKeySecret.name -}}
{{- else -}}
{{- printf "%s-master-key" (include "skquad.llmGatewayName" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "skquad.gatewayInternalTokenSecretName" -}}
{{- if .Values.toolGateway.internalTokenSecret.name -}}
{{- .Values.toolGateway.internalTokenSecret.name -}}
{{- else -}}
{{- printf "%s-internal-token" (include "skquad.toolGatewayName" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "skquad.webName" -}}
{{- printf "%s-web" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.webImage" -}}
{{- printf "%s:%s" .Values.image.web.repository (.Values.image.web.tag | default .Chart.AppVersion) -}}
{{- end -}}

{{- define "skquad.postgresName" -}}
{{- printf "%s-postgres" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.postgresSecretName" -}}
{{- if .Values.postgres.existingSecret -}}
{{- .Values.postgres.existingSecret -}}
{{- else -}}
{{- include "skquad.postgresName" . -}}
{{- end -}}
{{- end -}}

{{- define "skquad.embedderName" -}}
{{- printf "%s-embedder" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.embedderImage" -}}
{{- printf "%s:%s" .Values.embedder.image.repository (.Values.embedder.image.tag | default .Chart.AppVersion) -}}
{{- end -}}

{{- define "skquad.toolGatewayName" -}}
{{- printf "%s-tool-gateway" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.toolGatewayImage" -}}
{{- printf "%s:%s" .Values.image.toolGateway.repository (.Values.image.toolGateway.tag | default .Chart.AppVersion) -}}
{{- end -}}

{{- /* S-364 step 1: dedicated in-cluster fence canary (headless Service name). */ -}}
{{- define "skquad.fenceCanaryName" -}}
{{- printf "%s-fence-canary" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- /*
S-364: is the fence canary in use? "true" or "". The canary objects render
and the gateway probes them only when ALL hold:
  - toolGateway.fenceCanary.enabled (the default);
  - toolGateway.boundaryCanary is empty (an explicit canary always wins, and
    then the fence-canary pods would run with nothing probing them);
  - toolGateway.boundaryVerifier is "probe" (static and none never dial a
    canary, so they keep the pre-S-364 single-value env).
toolGateway.enabled is checked by the callers.
*/ -}}
{{- define "skquad.fenceCanaryActive" -}}
{{- if and .Values.toolGateway.fenceCanary.enabled (not .Values.toolGateway.boundaryCanary) (eq (trim (toString .Values.toolGateway.boundaryVerifier)) "probe") -}}
true
{{- end -}}
{{- end -}}

{{- /*
S-364: the gateway's boundary-probe canary list (SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY).
  1. toolGateway.boundaryCanary non-empty -> used verbatim (explicit
     override; it wins over the fence canary, so a values file that set it
     keeps rendering now that the fence canary is on by default, and the
     fence-canary objects are then not rendered).
  2. the fence canary is in use (skquad.fenceCanaryActive: enabled, the
     default, with the probe verifier) -> the fence canary on :80 AND :443
     (comma list: needs a gateway image with S-364 step 1). It REPLACES the
     API Service canary.
  3. otherwise -> kubernetes.default.svc:443 (the API Service canary;
     single value, understood by every gateway image).
The canary host is the short <svc>.<ns>.svc form, resolved through the
pod's DNS search path (like kubernetes.default.svc), so it works whatever
the cluster domain is.
*/ -}}
{{- define "skquad.toolGatewayBoundaryCanary" -}}
{{- if .Values.toolGateway.boundaryCanary -}}
{{- .Values.toolGateway.boundaryCanary -}}
{{- else if include "skquad.fenceCanaryActive" . -}}
{{- $host := printf "%s.%s.svc" (include "skquad.fenceCanaryName" .) .Release.Namespace -}}
{{- printf "%s:80,%s:443" $host $host -}}
{{- else -}}
kubernetes.default.svc:443
{{- end -}}
{{- end -}}

{{- /* TG-6: browser service quarantine zone helpers */ -}}
{{- define "skquad.browserServiceName" -}}
{{- printf "%s-browser-service" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.browserServiceImage" -}}
{{- printf "%s:%s" .Values.browserService.image.repository (.Values.browserService.image.tag | default .Chart.AppVersion) -}}
{{- end -}}

{{- define "skquad.httpProxyImage" -}}
{{- printf "%s:%s" .Values.browserService.proxyImage.repository (.Values.browserService.proxyImage.tag | default .Chart.AppVersion) -}}
{{- end -}}

{{- define "skquad.browserInternalTokenSecretName" -}}
{{- if .Values.browserService.internalTokenSecret.name -}}
{{- .Values.browserService.internalTokenSecret.name -}}
{{- else -}}
{{- printf "%s-internal-token" (include "skquad.browserServiceName" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- /*
S-375: "true" when per-agent browser pods are on (docs/browser-per-agent.md
§5). One value drives the CP, operator and gateway so they cannot disagree.
*/ -}}
{{- define "skquad.browserPerAgent" -}}
{{- if and .Values.browserService.enabled .Values.browserService.perAgent.enabled -}}true{{- end -}}
{{- end -}}

{{- /* The shared http-proxy Deployment and Service (ADR-0027, renamed
from browser-proxy by ADR-0029 D7). */ -}}
{{- define "skquad.httpProxyName" -}}
{{- printf "%s-http-proxy" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- /* ADR-0029 D2/D7: the proxy's own namespace. It must be a DNS label
and differ from the release and browser namespaces: its default-deny
policies cover the whole namespace. */ -}}
{{- define "skquad.httpProxyNamespace" -}}
{{- $ns := toString .Values.browserService.proxy.namespace -}}
{{- if not (regexMatch "^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$" $ns) -}}
{{- fail "browserService.proxy.namespace must be a namespace name (a DNS label)" -}}
{{- end -}}
{{- if or (eq $ns .Release.Namespace) (eq $ns (toString .Values.browserService.namespace)) -}}
{{- fail "browserService.proxy.namespace must differ from the release namespace and browserService.namespace: the proxy's default-deny policies cover its whole namespace" -}}
{{- end -}}
{{- $ns -}}
{{- end -}}

{{- /* S-467: the proxy's read-only ClusterRole and binding. ':' cannot
appear in a namespace name, so two installs never share it (as
skquad.apiServerTokenReviewName). */ -}}
{{- define "skquad.httpProxyCallerRulesName" -}}
{{- printf "%s:%s-callers" (include "skquad.httpProxyNamespace" .) (include "skquad.httpProxyName" .) -}}
{{- end -}}

{{- /* ADR-0029 D5 (S-467): "true" when agent egress through the shared
proxy is on, else empty. Fails the render when it is not an unquoted
boolean, when the proxy or its caller rules are off (without caller rules
the proxy would serve an agent like a browser: any public host), or when
the spoofing drill is not recorded as passed on this cluster (D4). */ -}}
{{- define "skquad.agentEgress" -}}
{{- $on := .Values.agentEgress.enabled -}}
{{- if not (kindIs "bool" $on) -}}
{{- fail "agentEgress.enabled must be an unquoted boolean" -}}
{{- end -}}
{{- if $on -}}
{{- if not .Values.browserService.enabled -}}
{{- fail "agentEgress.enabled requires browserService.enabled (the shared proxy runs with the browser service)" -}}
{{- end -}}
{{- $cr := .Values.browserService.proxy.callerRules -}}
{{- if not (and $cr $cr.enabled) -}}
{{- fail "agentEgress.enabled requires browserService.proxy.callerRules.enabled: without caller rules the proxy would let an agent reach any public host" -}}
{{- end -}}
{{- $passed := .Values.agentEgress.spoofDrillPassed -}}
{{- if not (and (kindIs "bool" $passed) $passed) -}}
{{- fail "agentEgress.enabled requires agentEgress.spoofDrillPassed=true (an unquoted boolean): run scripts/security-drills/egress_spoof_drill.sh on this cluster first; the proxy identifies callers by pod IP, which is safe only if the network plugin drops forged sources (ADR-0029 D4)" -}}
{{- end -}}
{{- if not (regexMatch "^[0-9]{4}-[0-9]{2}-[0-9]{2}$" (toString .Values.agentEgress.spoofDrillPassedOn)) -}}
{{- fail "agentEgress.spoofDrillPassed needs agentEgress.spoofDrillPassedOn: the date the drill passed on this cluster, YYYY-MM-DD" -}}
{{- end -}}
true
{{- end -}}
{{- end -}}

{{- /* The labels that select the shared http-proxy pods, as JSON. */ -}}
{{- define "skquad.httpProxyPodLabels" -}}
{{- dict "app.kubernetes.io/name" (include "skquad.name" .) "app.kubernetes.io/instance" .Release.Name "app.kubernetes.io/component" "http-proxy" | toJson -}}
{{- end -}}

{{- /* The shared http-proxy's URL: Chromium's BROWSER_PROXY and the
agents' HTTPS_PROXY. */ -}}
{{- define "skquad.httpProxyURL" -}}
{{- printf "http://%s.%s.svc.cluster.local:%v" (include "skquad.httpProxyName" .) (include "skquad.httpProxyNamespace" .) .Values.browserService.proxyPort -}}
{{- end -}}

{{- define "skquad.browserTokenKeySecretName" -}}
{{- required "browserService.perAgent.enabled requires browserService.perAgent.tokenKeySecret.name: a pre-created Secret in the release namespace holding K (at least 32 bytes, e.g. `openssl rand -hex 32`)" .Values.browserService.perAgent.tokenKeySecret.name -}}
{{- end -}}

{{- /*
S-419: a RuntimeClass name for operator-built pods, trimmed, or "" when
unset. A value the API server would reject (not a DNS-1123 subdomain) fails
the render, so a typo never reaches the operator.
Usage: include "skquad.runtimeClassName" (list "<values path>" <value>)
*/ -}}
{{- define "skquad.runtimeClassName" -}}
{{- $field := index . 0 -}}
{{- $name := index . 1 | default "" | toString | trim -}}
{{- if and $name (or (gt (len $name) 253) (not (regexMatch "^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$" $name))) -}}
{{- fail (printf "%s %q is not a valid RuntimeClass name: use the metadata.name of a RuntimeClass on the cluster (lowercase letters, digits, '-' and '.'; at most 253 characters), e.g. gvisor or kata" $field $name) -}}
{{- end -}}
{{- $name -}}
{{- end -}}

{{- /* TG-10: terminal-service (Terminal-as-a-Service) helpers */ -}}
{{- define "skquad.terminalServiceName" -}}
{{- printf "%s-terminal-service" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.terminalServiceImage" -}}
{{- printf "%s:%s" .Values.terminalService.image.repository (.Values.terminalService.image.tag | default .Chart.AppVersion) -}}
{{- end -}}

{{- define "skquad.stepCAName" -}}
{{- printf "%s-step-ca" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.stepCAImage" -}}
{{- printf "%s:%s" .Values.terminalService.stepCA.image.repository .Values.terminalService.stepCA.image.tag -}}
{{- end -}}

{{- define "skquad.terminalInternalTokenSecretName" -}}
{{- if .Values.terminalService.internalTokenSecret.name -}}
{{- .Values.terminalService.internalTokenSecret.name -}}
{{- else -}}
{{- printf "%s-internal-token" (include "skquad.terminalServiceName" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- /*
S-378: drift detection is on only when the terminal service is on too
(the drift CronJob lives in its namespace). "true" or "".
*/ -}}
{{- define "skquad.driftEnabled" -}}
{{- if and .Values.terminalService.enabled .Values.terminalService.drift.enabled -}}true{{- end -}}
{{- end -}}

{{- /*
S-378: the ONE Secret (name and key) that holds the drift ingest token.
The drift-check CronJob sends it and the api-server checks it
(SKQUAD_DRIFT_INGEST_TOKEN on both sides). terminalService.drift.
ingestTokenSecret.name names a pre-created Secret; otherwise the chart
renders <terminal-service>-drift-token from the inline ingestToken.
Only call it with drift enabled: with neither a Secret name nor an
inline token the render fails, because the runner would refuse to start
and the CP would answer 503 drift_ingest_unconfigured.
*/ -}}
{{- define "skquad.driftIngestTokenSecretName" -}}
{{- $d := .Values.terminalService.drift -}}
{{- $secret := $d.ingestTokenSecret | default dict -}}
{{- if not (or (trim (toString ($secret.name | default ""))) (trim (toString ($d.ingestToken | default "")))) -}}
{{- fail "terminalService.drift.enabled needs a drift ingest token: set terminalService.drift.ingestTokenSecret.name to a pre-created Secret (recommended) or terminalService.drift.ingestToken inline" -}}
{{- end -}}
{{- if not (trim (toString ($secret.key | default ""))) -}}
{{- fail "terminalService.drift.ingestTokenSecret.key must not be empty" -}}
{{- end -}}
{{- $secret.name | default (printf "%s-drift-token" (include "skquad.terminalServiceName" .)) -}}
{{- end -}}

{{- /*
S-378: "true" when apiServer.extraEnv already sets
SKQUAD_DRIFT_INGEST_TOKEN (the manual workaround before S-378). The
chart then keeps that entry and adds none of its own, so the pod never
gets the variable twice.
*/ -}}
{{- define "skquad.apiServerExtraEnvSetsDriftToken" -}}
{{- range .Values.apiServer.extraEnv | default list -}}
{{- if and (kindIs "map" .) (eq (toString (get . "name")) "SKQUAD_DRIFT_INGEST_TOKEN") -}}true{{- end -}}
{{- end -}}
{{- end -}}


{{- /* MIG-7: scoped k8s/gitops MCP server helpers */ -}}
{{- define "skquad.k8sMcpName" -}}
{{- printf "%s-k8s-mcp" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.k8sMcpImage" -}}
{{- printf "%s:%s" .Values.image.k8sMcp.repository (.Values.image.k8sMcp.tag | default .Chart.AppVersion) -}}
{{- end -}}

{{- /*
S-361 (SEC-0.4): apiServer.authMode has no default and fails closed.
Returns the validated mode ("oidc", "token" or "dev") for SKQUAD_AUTH_MODE.
  - unset or anything else -> render fails;
  - dev -> also needs apiServer.devAuth.acknowledgeInsecure=true, because
    dev mode makes every caller a platform admin with no login.
*/ -}}
{{- define "skquad.apiServerAuthMode" -}}
{{- $mode := .Values.apiServer.authMode | default "" | toString | trim -}}
{{- if eq $mode "dev" -}}
{{- if ne (dig "devAuth" "acknowledgeInsecure" false .Values.apiServer | toString) "true" -}}
{{- fail "apiServer.authMode=dev makes every caller of the API a platform admin, with no login. For a development install, set apiServer.devAuth.acknowledgeInsecure=true to accept that; otherwise use apiServer.authMode=oidc. See charts/skquad/README.md, Authentication mode." -}}
{{- end -}}
dev
{{- else if eq $mode "oidc" -}}
oidc
{{- else if eq $mode "token" -}}
{{- if and .Values.web.enabled .Values.web.oidc.enabled -}}
{{- fail "apiServer.authMode=token cannot be combined with web.oidc.enabled: the web would sign in with OIDC and the API would refuse those tokens. Turn web.oidc.enabled off, or use apiServer.authMode=oidc." -}}
{{- end -}}
token
{{- else if eq $mode "" -}}
{{- fail "apiServer.authMode is required: set it to \"oidc\" (with apiServer.oidc.issuer and apiServer.oidc.audience), to \"token\" (sign in with a Kubernetes ServiceAccount token), or to \"dev\" for a development install only (no login; every caller is a platform admin; also needs apiServer.devAuth.acknowledgeInsecure=true). The chart no longer defaults to dev. See charts/skquad/README.md, Authentication mode." -}}
{{- else -}}
{{- fail (printf "apiServer.authMode %q is not supported: use \"oidc\" or \"token\", or \"dev\" for a development install only. See charts/skquad/README.md, Authentication mode." $mode) -}}
{{- end -}}
{{- end -}}

{{- /* ADR-0032: token auth mode. The ServiceAccount the chart creates as
the console admin, the usernames the API admits, and the command that makes
a token. */ -}}
{{- define "skquad.tokenAdminName" -}}
{{- printf "%s-admin" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.tokenAdmins" -}}
{{- $own := printf "system:serviceaccount:%s:%s" .Release.Namespace (include "skquad.tokenAdminName" .) -}}
{{- concat (list $own) (dig "tokenAuth" "additionalAdmins" (list) .Values.apiServer) | join "," -}}
{{- end -}}

{{- define "skquad.tokenAudience" -}}
{{- dig "tokenAuth" "audience" "" .Values.apiServer | default "skquad-console" -}}
{{- end -}}

{{- define "skquad.tokenCommand" -}}
{{- printf "kubectl -n %s create token %s --audience=%s --duration=8h" .Release.Namespace (include "skquad.tokenAdminName" .) (include "skquad.tokenAudience" .) -}}
{{- end -}}

{{- /* S-361: true when dev mode may serve non-loopback callers.
S-394: never together with the chart's own Ingress or IngressRoute, which
would hand platform admin to anyone who reaches the ingress. allowRemote
is for deliberate in-cluster development only (the web app pod reaching
the API); a laptop install uses kubectl port-forward, which is loopback. */ -}}
{{- define "skquad.devAuthAllowRemote" -}}
{{- if and (eq (include "skquad.apiServerAuthMode" .) "dev") (eq (dig "devAuth" "allowRemote" false .Values.apiServer | toString) "true") -}}
{{- if or .Values.ingress.enabled .Values.ingressRoute.enabled -}}
{{- fail "apiServer.devAuth.allowRemote=true cannot be combined with ingress.enabled or ingressRoute.enabled: in dev mode every caller is a platform admin with no login, so anyone who reaches the ingress would be one. Use kubectl port-forward (loopback, no allowRemote) or apiServer.authMode=oidc. See charts/skquad/README.md, Authentication mode." -}}
{{- end -}}
true
{{- end -}}
{{- end -}}

{{- /* S-394: the text templates/NOTES.txt prints after helm install or
upgrade. A helper so scripts/check_auth_mode_template.sh can render it
(helm template does not render NOTES.txt). */ -}}
{{- define "skquad.notes" -}}
skquad {{ .Chart.AppVersion }} is installed in namespace {{ .Release.Namespace }} (chart {{ .Chart.Version }}).
{{- if eq (include "skquad.apiServerAuthMode" .) "dev" }}

WARNING: development auth mode (apiServer.authMode=dev). There is no
login: every caller of the API is a platform admin. Development installs
only; use apiServer.authMode=oidc anywhere else.
{{- if include "skquad.devAuthAllowRemote" . }}

apiServer.devAuth.allowRemote=true: the API accepts callers from other
pods, so any pod that reaches it, agent pods included, is a platform
admin. Do not run untrusted agents or prompts on this install.
{{- else }}

The API serves loopback callers only. Reach it with:

  kubectl -n {{ .Release.Namespace }} port-forward service/{{ include "skquad.apiServerName" . }} 8080:80
{{- end }}
{{- else if eq (include "skquad.apiServerAuthMode" .) "token" }}

Sign-in: Kubernetes ServiceAccount token. Create one with:

  {{ include "skquad.tokenCommand" . }}
{{- if .Values.web.enabled }}

then open http://localhost:3000 after:

  kubectl -n {{ .Release.Namespace }} port-forward service/{{ include "skquad.webName" . }} 3000:80
{{- end }}
{{- else }}

Sign-in: OIDC ({{ .Values.apiServer.oidc.issuer | default "issuer not set" }}).
{{- end }}
{{- end -}}

{{- /* S-431 (ADR-0026): the platform services the dashboard shows, as
"id=namespace/deployment,..." in display order. Only services this
release installs are listed. The api-server's Deployment read RBAC is
pinned to the same names. */ -}}
{{- define "skquad.platformServices" -}}
{{- $ns := .Release.Namespace -}}
{{- $entries := list (printf "control-plane=%s/%s" $ns (include "skquad.apiServerName" .)) (printf "llm-gateway=%s/%s" $ns (include "skquad.llmGatewayName" .)) -}}
{{- if .Values.toolGateway.enabled -}}
{{- $entries = append $entries (printf "tool-gateway=%s/%s" $ns (include "skquad.toolGatewayName" .)) -}}
{{- end -}}
{{- if and .Values.browserService.enabled (not (include "skquad.browserPerAgent" .)) -}}
{{- $entries = append $entries (printf "browser=%s/%s" .Values.browserService.namespace (include "skquad.browserServiceName" .)) -}}
{{- end -}}
{{- if .Values.terminalService.enabled -}}
{{- $entries = append $entries (printf "terminal=%s/%s" .Values.terminalService.namespace (include "skquad.terminalServiceName" .)) -}}
{{- end -}}
{{- if .Values.embedder.enabled -}}
{{- $entries = append $entries (printf "memory-embedder=%s/%s" $ns (include "skquad.embedderName" .)) -}}
{{- end -}}
{{- $entries = append $entries (printf "operator=%s/%s" $ns (include "skquad.operatorName" .)) -}}
{{- join "," $entries -}}
{{- end -}}
