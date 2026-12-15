// Package buildinfo exposes build-time identification for the gateway.
//
// Version and Commit are overridden at link time, for example:
//
//	go build -ldflags "-X github.com/saurabhraghuvanshii/querybridge/internal/buildinfo.Version=v0.1.0" ./cmd/querybridge
package buildinfo

// ServiceName is the stable service identifier reported by health endpoints.
const ServiceName = "querybridge-gateway"

var (
	// Version is the semantic version of the build ("dev" for local builds).
	Version = "dev"
	// Commit is the VCS revision of the build ("unknown" for local builds).
	Commit = "unknown"
)
