//go:build windows

package dockerdeploy

import (
	"net"
	"path/filepath"
	"testing"

	winio "github.com/Microsoft/go-winio"
)

// listenAppEngineV1 opens a real local engine endpoint.
func listenAppEngineV1(t *testing.T) (net.Listener, string) {
	t.Helper()
	name := "reploy-test-" + filepath.Base(filepath.Dir(t.TempDir())) + "-" + filepath.Base(t.TempDir())
	listener, err := winio.ListenPipe(`\\.\pipe\`+name, nil)
	if err != nil {
		t.Fatal(err)
	}
	return listener, "npipe:////./pipe/" + name
}
