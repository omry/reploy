//go:build windows

package deploy

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// MoveFileEx without MOVEFILE_REPLACE_EXISTING fails rather than replace an
// existing name; write-through makes the move durable before it returns. The
// held parent identity is checked around the path-based call.
func placeRunIDFileNativeV1(root *os.Root, parent string, temporary string, name string) error {
	if err := requireRunIDFileParentV1(root, parent); err != nil {
		return err
	}
	source, err := windows.UTF16PtrFromString(filepath.Join(parent, temporary))
	if err != nil {
		return err
	}
	destination, err := windows.UTF16PtrFromString(filepath.Join(parent, name))
	if err != nil {
		return err
	}
	moveErr := windows.MoveFileEx(source, destination, windows.MOVEFILE_WRITE_THROUGH)
	return errors.Join(moveErr, requireRunIDFileParentV1(root, parent))
}

// Windows has no directory sync; durability follows syncAtomicStateDirectory.
func syncRunIDFileParentNativeV1(*os.Root) error { return nil }
