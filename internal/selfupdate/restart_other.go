//go:build !unix

package selfupdate

// restartSupported is false: a running binary cannot be replaced and
// re-executed in place here. Update checks still work; upgrades are manual.
const restartSupported = false

// Restart is not supported on this operating system.
func Restart(string, []string) error { return ErrUnsupported }

type installLock struct{}

func tryInstallLock(string) (*installLock, error) { return &installLock{}, nil }

func (*installLock) Close() error { return nil }
