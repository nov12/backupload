// Package container tells whether backupload runs from its container image.
// There the program is part of the image, so it is upgraded by pulling a new
// one, and the web UI has to listen on the container's network to be reached.
package container

import "os"

// EnvVar is set by the Dockerfile.
const EnvVar = "BACKUPLOAD_CONTAINER"

// Image reports whether this process runs from the container image.
func Image() bool { return os.Getenv(EnvVar) != "" }
