// Package version holds the build version, set at link time with -ldflags.
package version

// Version is overwritten by the build (-X .../internal/version.Version=<git describe>).
var Version = "dev"

// String returns the build version, or "dev" for local builds.
func String() string {
	if Version == "" {
		return "dev"
	}
	return Version
}
