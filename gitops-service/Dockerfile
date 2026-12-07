# GP-1: gitops service. Standalone Go module (no ../shared replace),
# builds with context gitops-service:
#   docker build -f gitops-service/Dockerfile gitops-service
ARG GO_VERSION=1.26.11

FROM golang:${GO_VERSION}-alpine AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/skquad-gitops-service ./cmd/gitopsvc

# Hardened minimal runtime: no shell, no git binary (the service speaks
# the GitHub Git Data API directly — the PAT is repo-scoped and never
# touches disk outside the mounted file). Read-only rootfs is enforced
# at the pod securityContext.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/skquad-gitops-service /usr/local/bin/skquad-gitops-service
EXPOSE 8080
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/skquad-gitops-service"]
