// Package version holds the dashboard build version, set at link time with
// -ldflags "-X github.com/finn-freitag/modelbox/internal/dashboard/version.Version=v1.2.3".
package version

// Version is the build version ("dev" for local builds).
var Version = "dev"
