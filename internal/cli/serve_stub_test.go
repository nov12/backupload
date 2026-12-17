//go:build !webui

package cli

import (
	"strings"
	"testing"
)

func TestWebUICommandsExplainMissingBuild(t *testing.T) {
	for _, command := range []string{"serve", "hash-password"} {
		_, _, err := runCLI(command)
		if err == nil || !strings.Contains(err.Error(), "-tags webui") {
			t.Fatalf("%s: expected a hint about the webui build, got %v", command, err)
		}
	}
	stdout, _, err := runCLI("version")
	if err != nil || strings.Contains(stdout, "webui") {
		t.Fatalf("CLI build version must not claim webui: %q %v", stdout, err)
	}
}
