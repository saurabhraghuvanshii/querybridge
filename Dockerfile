# syntax=docker/dockerfile:1
# Multi-stage build: static Go binary on a distroless, non-root base image.
# Base images are pinned by tag and digest.

FROM golang:1.26.12-alpine@sha256:d8fb4fff81351d1107e8cf6e1e542e556dcb78bb55e70631c65813e4a4e685dd AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOFLAGS=-trimpath GOTOOLCHAIN=local
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG VERSION=dev
ARG COMMIT=unknown
RUN go build -ldflags "-s -w \
      -X github.com/saurabhraghuvanshii/querybridge/internal/buildinfo.Version=${VERSION} \
      -X github.com/saurabhraghuvanshii/querybridge/internal/buildinfo.Commit=${COMMIT}" \
    -o /out/querybridge ./cmd/querybridge

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/querybridge /querybridge
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/querybridge"]
