// Package version holds the build version, set at link time by the Makefile:
//
//	go build -ldflags "-X github.com/praveshphp/ulmetry/internal/version.Version=v1.2.3"
package version

// Version is "dev" for local `go run` builds.
var Version = "dev"
