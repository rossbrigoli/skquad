# TG-3: builds from the REPOSITORY ROOT context because go.mod `replace`s
# the shared module at ../shared. Build with:
#   docker build -f control-plane/Dockerfile .
ARG GO_VERSION=1.26.12

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS build
ARG TARGETARCH
WORKDIR /src

COPY shared/go.mod shared/go.sum ./shared/
COPY control-plane/go.mod control-plane/go.sum ./control-plane/
WORKDIR /src/control-plane
RUN go mod download

COPY shared /src/shared
COPY control-plane /src/control-plane
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/skquad-api ./cmd/api \
 && CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/embed-backfill ./cmd/embed-backfill

FROM alpine:3.25
# Build commit for /versionz and the About page. CI's images workflow
# passes it as a build arg; local builds leave it empty ("unknown").
ARG SKQUAD_COMMIT=""
ENV SKQUAD_COMMIT=${SKQUAD_COMMIT}
# S-441: take the Alpine security fixes published since the base image was
# built (busybox, openssl, zlib); the image scan reports them otherwise.
RUN apk upgrade --no-cache \
    && apk add --no-cache ca-certificates \
    && adduser -D -H -u 65532 skquad
COPY --from=build /out/skquad-api /usr/local/bin/skquad-api
# S-212: ship the backfill binary too so a model change can re-embed
# existing memories without a separate image (used by the Helm
# post-upgrade hook Job, or manually via kubectl exec).
COPY --from=build /out/embed-backfill /usr/local/bin/embed-backfill
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["skquad-api"]
