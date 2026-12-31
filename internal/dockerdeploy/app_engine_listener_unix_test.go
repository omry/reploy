//go:build !windows

package dockerdeploy

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// listenAppEngineV1 opens a real local engine endpoint. Its path stays short,
// because Unix limits the length of a socket path.
func listenAppEngineV1(t *testing.T) (net.Listener, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "app-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "engine.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	return listener, "unix://" + path
}
