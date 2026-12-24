//go:build integration

package tests

import (
	"os"
	"os/exec"
	"testing"
)

// TestKind always creates an isolated cluster with a private kubeconfig.
func TestKind(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "bash", "tests/kind.sh")
	cmd.Dir = ".."
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
}
