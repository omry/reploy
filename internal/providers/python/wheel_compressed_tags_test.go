package python

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/omry/reploy/internal/canonical"
)

func TestOrdinaryWheelInspectionExpandsCompressedMetadataTags(t *testing.T) {
	for _, tc := range []struct {
		name, suffix, fields string
		want                 []string
	}{
		{"python", "py2.py3-none-any", "Tag: Py2.Py3-none-ANY\n", []string{"py2-none-any", "py3-none-any"}},
		{"abi", "cp313-abi3.cp313-any", "Tag: cp313-abi3.cp313-any\n", []string{"cp313-abi3-any", "cp313-cp313-any"}},
		{"rignore manylinux", "cp313-cp313-manylinux_2_17_x86_64.manylinux2014_x86_64", "Tag: cp313-cp313-manylinux_2_17_x86_64.manylinux2014_x86_64\n", []string{"cp313-cp313-manylinux2014_x86_64", "cp313-cp313-manylinux_2_17_x86_64"}},
		{"cartesian product", "py2.py3-abi3.none-any.linux_x86_64", "Tag: py2.py3-abi3.none-any.linux_x86_64\n", []string{"py2-abi3-any", "py2-abi3-linux_x86_64", "py2-none-any", "py2-none-linux_x86_64", "py3-abi3-any", "py3-abi3-linux_x86_64", "py3-none-any", "py3-none-linux_x86_64"}},
		{"repeated expanded fields", "py2.py3-none-any", "Tag: py3-none-any\nTag: py2-none-any\n", []string{"py2-none-any", "py3-none-any"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filename := "demo-1-" + tc.suffix + ".whl"
			content := testInspectionWheel(t, filename, "demo", "1", "Name: demo\nVersion: 1\nRequires-Dist: requests\n", "Wheel-Version: 1.0\nRoot-Is-Purelib: false\n"+tc.fields, "")
			descriptor := testInspectionDescriptor(content, filename)
			observed, err := InspectWheelReaderV1(context.Background(), bytes.NewReader(content), int64(len(content)), filename, descriptor)
			if err != nil {
				t.Fatal(err)
			}
			if observed.Filename != filename || observed.Artifact != descriptor || !reflect.DeepEqual(observed.FilenameTags, tc.want) || !reflect.DeepEqual(observed.InternalTags, tc.want) {
				t.Fatalf("inspection = %#v; want tags %#v and original identity", observed, tc.want)
			}
			dir := t.TempDir()
			file := filepath.Join(dir, filename)
			if err := os.WriteFile(file, content, 0o600); err != nil {
				t.Fatal(err)
			}
			derived, metadata, err := DescribeSourceWheelFileV1(file, descriptor.LogicalPath)
			if err != nil || derived != descriptor || !reflect.DeepEqual(metadata.Tags, tc.want) {
				t.Fatalf("source description = %#v, %#v, %v", derived, metadata, err)
			}
			metadata, err = InspectSourceWheelFileV1(file, descriptor)
			if err != nil || !reflect.DeepEqual(metadata.Tags, tc.want) {
				t.Fatalf("source inspection = %#v, %v", metadata, err)
			}
			wheel, err := inspectWheel(context.Background(), file)
			if err != nil || wheel.Filename != filename || !reflect.DeepEqual(wheel.Tags, tc.want) {
				t.Fatalf("prepared inspection = %#v, %v", wheel, err)
			}
			if got, err := InspectPreparedWheelDistributionsV1(context.Background(), dir); err != nil || !reflect.DeepEqual(got, []string{"demo"}) {
				t.Fatalf("prepared distributions = %#v, %v", got, err)
			}
			if got, err := InspectWheelDeclaredDependenciesV1(file, []string{"requests"}); err != nil || !reflect.DeepEqual(got, []string{"requests"}) {
				t.Fatalf("path dependencies = %#v, %v", got, err)
			}
			if got, err := InspectWheelDeclaredDependenciesReaderV1(bytes.NewReader(content), int64(len(content)), descriptor, []string{"requests"}); err != nil || !reflect.DeepEqual(got, []string{"requests"}) {
				t.Fatalf("reader dependencies = %#v, %v", got, err)
			}
			wrong := descriptor
			wrong.SHA256 = canonical.Digest("sha256:" + strings.Repeat("0", 64))
			if _, err := InspectWheelReaderV1(context.Background(), bytes.NewReader(content), int64(len(content)), filename, wrong); err == nil || !strings.Contains(err.Error(), "digest") {
				t.Fatalf("wrong digest: %v", err)
			}
		})
	}
}

func TestOrdinaryWheelInspectionRejectsInvalidCompressedMetadataTags(t *testing.T) {
	many := make([]string, 1025)
	var repeated strings.Builder
	for i := range many {
		many[i] = fmt.Sprintf("p%d", i)
		fmt.Fprintf(&repeated, "Tag: %s-none-any\n", many[i])
	}
	for _, fields := range []string{
		"Tag: py3..py2-none-any\n",
		"Tag: .py3-none-any\n",
		"Tag: py3-none.-any\n",
		"Tag: py3-none-any.\n",
		"Tag: py3-none-any-extra\n",
		"Tag: py3-none-!bad.any\n",
		"Tag: py3-none-K.any\n",
		"Tag: py3.py3-none-any\n",
		"Tag: py2.py3-none-any\nTag: PY3-none-ANY\n",
		"Tag: py2.py3-none-any\nTag: py2.py3-none-any\n",
		"Tag: " + strings.Join(many, ".") + "-none-any\n",
		repeated.String(),
	} {
		filename := "demo-1-py3-none-any.whl"
		content := testInspectionWheel(t, filename, "demo", "1", "Name: demo\nVersion: 1\n", "Wheel-Version: 1.0\nRoot-Is-Purelib: true\n"+fields, "")
		if _, err := InspectWheelReaderV1(context.Background(), bytes.NewReader(content), int64(len(content)), filename, testInspectionDescriptor(content, filename)); err == nil {
			t.Errorf("accepted invalid or excessive tags: %.100q", fields)
		}
	}
}

func TestOrdinaryWheelInspectionBoundsAggregateExpandedTagBytes(t *testing.T) {
	group := make([]string, 16)
	for i := range group {
		group[i] = fmt.Sprintf("t%d", i)
	}
	suffix := "-" + strings.Join(group, ".") + "-" + strings.Join(group, ".") + "\n"
	first := "Tag: " + strings.Repeat("a", 3000) + suffix
	second := "Tag: " + strings.Repeat("b", 3000) + suffix
	filename := "demo-1-py3-none-any.whl"
	inspect := func(fields string) error {
		content := testInspectionWheel(t, filename, "demo", "1", "Name: demo\nVersion: 1\n", "Wheel-Version: 1.0\nRoot-Is-Purelib: true\n"+fields, "")
		_, err := InspectWheelReaderV1(context.Background(), bytes.NewReader(content), int64(len(content)), filename, testInspectionDescriptor(content, filename))
		return err
	}
	// Each field has only 256 tags and is below the expanded byte budget.
	if err := inspect(first); err != nil {
		t.Fatalf("single compressed field: %v", err)
	}
	if err := inspect(second); err != nil {
		t.Fatalf("second compressed field alone: %v", err)
	}
	if err := inspect(first + second); err == nil || !strings.Contains(err.Error(), "expanded WHEEL tags exceed") {
		t.Fatalf("aggregate byte budget: %v", err)
	}
}
