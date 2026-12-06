package portabletool_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/omry/reploy/internal/portabletool"
)

func TestExpandWheelTagV1BoundsCartesianProduct(t *testing.T) {
	group := func(n int) string {
		values := make([]string, n)
		for i := range values {
			values[i] = fmt.Sprintf("t%d", i)
		}
		return strings.Join(values, ".")
	}
	tag := group(8) + "-" + group(8) + "-" + group(16)
	tags, err := portabletool.ExpandWheelTagV1(tag)
	if err != nil || len(tags) != 1024 {
		t.Fatalf("limit: got %d tags, %v", len(tags), err)
	}
	for _, tag := range []string{group(8) + "-" + group(8) + "-" + group(17), group(1025) + "-none-any", "py3.py3-none-any", "py3-none..abi3-any", "py3-none-any-extra"} {
		if _, err := portabletool.ExpandWheelTagV1(tag); err == nil {
			t.Errorf("accepted invalid or excessive expansion: %.100q", tag)
		}
		if _, err := portabletool.ProjectWheelFilenameV1("demo-1-" + tag + ".whl"); err == nil {
			t.Errorf("filename accepted invalid or excessive expansion: %.100q", tag)
		}
	}
}

func TestExpandWheelTagV1BoundsExpandedBytes(t *testing.T) {
	const limit = 1 << 20
	tag := strings.Repeat("a", limit-len("-none-any")) + "-none-any"
	tags, err := portabletool.ExpandWheelTagV1(tag)
	if err != nil || len(tags) != 1 || len(tags[0]) != limit {
		t.Fatalf("exact byte limit: got %d tags, %v", len(tags), err)
	}
	if _, err := portabletool.ExpandWheelTagV1("a" + tag); err == nil {
		t.Fatal("accepted excessive expanded bytes")
	}
	group := make([]string, 32)
	for i := range group {
		group[i] = fmt.Sprintf("t%d", i)
	}
	// Only 1,024 tags and 66 KiB input, but over 64 MiB expanded output.
	compressed := strings.Repeat("a", 64*1024) + "-" + strings.Join(group, ".") + "-" + strings.Join(group, ".")
	if _, err := portabletool.ExpandWheelTagV1(compressed); err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Fatalf("excessive byte expansion: %v", err)
	}
}
