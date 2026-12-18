//go:build !windows

package deploy

import "os"

// A hard link through the held parent descriptor fails rather than replace
// an existing name.
func placeRunIDFileNativeV1(root *os.Root, parent string, temporary string, name string) error {
	if err := requireRunIDFileParentV1(root, parent); err != nil {
		return err
	}
	return root.Link(temporary, name)
}

func syncRunIDFileParentNativeV1(root *os.Root) error {
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
