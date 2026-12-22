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
    -o /out/ ./cmd/querybridge ./cmd/querybridge-mcp
# Licences of everything linked into the binaries (docs/third-party.md).
RUN mkdir -p /licenses/go && cp "$(go env GOROOT)/LICENSE" /licenses/go/ \
 && go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}' ./cmd/querybridge ./cmd/querybridge-mcp \
  | sort -u | while read -r path dir; do \
      mkdir -p "/licenses/$path"; \
      find "$dir" -maxdepth 1 -type f \( -iname 'LICEN[CS]E*' -o -iname 'NOTICE*' -o -iname 'COPYING*' \) -exec cp {} "/licenses/$path/" \; ; \
      [ -n "$(ls "/licenses/$path")" ] || { echo "no licence text for $path" >&2; exit 1; }; \
    done

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/querybridge /querybridge
# Not a service: an MCP client starts it (docs/mcp.md).
COPY --from=build /out/querybridge-mcp /querybridge-mcp
COPY --from=build /licenses /licenses
COPY LICENSE /licenses/querybridge/LICENSE
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/querybridge"]
