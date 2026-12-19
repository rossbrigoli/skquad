ARG GO_VERSION=1.26.12

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS build
ARG TARGETARCH
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/skquad-operator ./cmd/manager

FROM alpine:3.25
# S-441: take the Alpine security fixes published since the base image was
# built (busybox, openssl, zlib); the image scan reports them otherwise.
RUN apk upgrade --no-cache \
    && apk add --no-cache ca-certificates \
    && adduser -D -H -u 65532 skquad
COPY --from=build /out/skquad-operator /usr/local/bin/skquad-operator
USER 65532:65532
EXPOSE 8080 8081
ENTRYPOINT ["skquad-operator"]
