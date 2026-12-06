// Package buildinfo holds build-time application identity. Values are
// overridden at link time for tagged releases and default to dev otherwise.
package buildinfo

// AppName is the user-facing application name shown in the window title.
const AppName = "V4Lens"

// ExecutableName is the installed binary name, also used as the release
// archive asset prefix.
const ExecutableName = "v4lens"

// DevVersion is the Version of builds without a release version injected.
const DevVersion = "dev"

// Version is overridden at build time for tagged releases and defaults to
// DevVersion.
var Version = DevVersion

// BuildDate is the RFC 3339 release build time, empty for non-release builds.
var BuildDate = ""
