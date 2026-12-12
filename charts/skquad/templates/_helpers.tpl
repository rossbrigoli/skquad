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
{{- printf "%s:%s" .Values.image.operator.repository .Values.image.operator.tag -}}
{{- end -}}

{{- define "skquad.apiServerName" -}}
{{- printf "%s-api-server" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.apiServerImage" -}}
{{- printf "%s:%s" .Values.image.apiServer.repository .Values.image.apiServer.tag -}}
{{- end -}}

{{- define "skquad.llmGatewayName" -}}
{{- printf "%s-llm-gateway" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.llmGatewayImage" -}}
{{- printf "%s:%s" .Values.image.llmGateway.repository .Values.image.llmGateway.tag -}}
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
{{- printf "%s:%s" .Values.image.web.repository .Values.image.web.tag -}}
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
{{- printf "%s:%s" .Values.embedder.image.repository .Values.embedder.image.tag -}}
{{- end -}}

{{- define "skquad.toolGatewayName" -}}
{{- printf "%s-tool-gateway" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.toolGatewayImage" -}}
{{- printf "%s:%s" .Values.image.toolGateway.repository .Values.image.toolGateway.tag -}}
{{- end -}}

{{- /* S-364 step 1: dedicated in-cluster fence canary (headless Service name). */ -}}
{{- define "skquad.fenceCanaryName" -}}
{{- printf "%s-fence-canary" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- /*
S-364: the gateway's boundary-probe canary list (SKQUAD_TOOL_GATEWAY_BOUNDARY_CANARY).
  1. toolGateway.fenceCanary.enabled -> the fence canary on :80 AND :443
     (comma list: needs a gateway image with S-364 step 1). It REPLACES
     the API Service canary. Setting toolGateway.boundaryCanary as well
     fails the render rather than silently overriding the canary.
  2. toolGateway.boundaryCanary non-empty -> used verbatim.
  3. otherwise -> kubernetes.default.svc:443 (the pre-step-1 default;
     single value, understood by every gateway image).
The canary host is the short <svc>.<ns>.svc form, resolved through the
pod's DNS search path (like kubernetes.default.svc), so it works whatever
the cluster domain is.
*/ -}}
{{- define "skquad.toolGatewayBoundaryCanary" -}}
{{- if .Values.toolGateway.fenceCanary.enabled -}}
{{- if .Values.toolGateway.boundaryCanary -}}
{{- fail "toolGateway.boundaryCanary overrides the fence canary; clear it, or disable fenceCanary (toolGateway.fenceCanary.enabled=false)" -}}
{{- end -}}
{{- $host := printf "%s.%s.svc" (include "skquad.fenceCanaryName" .) .Release.Namespace -}}
{{- printf "%s:80,%s:443" $host $host -}}
{{- else if .Values.toolGateway.boundaryCanary -}}
{{- .Values.toolGateway.boundaryCanary -}}
{{- else -}}
kubernetes.default.svc:443
{{- end -}}
{{- end -}}

{{- /* TG-6: browser service quarantine zone helpers */ -}}
{{- define "skquad.browserServiceName" -}}
{{- printf "%s-browser-service" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.browserServiceImage" -}}
{{- printf "%s:%s" .Values.browserService.image.repository .Values.browserService.image.tag -}}
{{- end -}}

{{- define "skquad.browserProxyImage" -}}
{{- printf "%s:%s" .Values.browserService.proxyImage.repository .Values.browserService.proxyImage.tag -}}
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

{{- define "skquad.browserTokenKeySecretName" -}}
{{- required "browserService.perAgent.enabled requires browserService.perAgent.tokenKeySecret.name: a pre-created Secret in the release namespace holding K (at least 32 bytes, e.g. `openssl rand -hex 32`)" .Values.browserService.perAgent.tokenKeySecret.name -}}
{{- end -}}

{{- /* TG-10: terminal-service (Terminal-as-a-Service) helpers */ -}}
{{- define "skquad.terminalServiceName" -}}
{{- printf "%s-terminal-service" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.terminalServiceImage" -}}
{{- printf "%s:%s" .Values.terminalService.image.repository .Values.terminalService.image.tag -}}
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


{{- /* GP-1: gitops service helpers */ -}}
{{- define "skquad.gitopsServiceName" -}}
{{- printf "%s-gitops-service" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.gitopsServiceImage" -}}
{{- printf "%s:%s" .Values.image.gitopsService.repository .Values.image.gitopsService.tag -}}
{{- end -}}

{{- /* MIG-7: scoped k8s/gitops MCP server helpers */ -}}
{{- define "skquad.k8sMcpName" -}}
{{- printf "%s-k8s-mcp" (include "skquad.fullname" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "skquad.k8sMcpImage" -}}
{{- printf "%s:%s" .Values.image.k8sMcp.repository .Values.image.k8sMcp.tag -}}
{{- end -}}
