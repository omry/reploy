package dockerdeploy

import (
	"archive/tar"
	"context"
	"path"
	"strings"
)

const imageDestinationNodeLimitV1 = 1000000
const imageDestinationMetadataLimitV1 = 64 << 20

type imageDestinationNodeV1 struct {
	name, link string
	kind       byte
}

// Shared by all retained layers and the working index. Charge before retaining
// entries, including implicit parents and extension-header payloads.
type imageDestinationBudgetV1 struct{ nodes, bytes int }

func (b *imageDestinationBudgetV1) charge(nodes, size int) error {
	if nodes < 0 || size < 0 || nodes > imageDestinationNodeLimitV1-b.nodes || size > imageDestinationMetadataLimitV1-b.bytes {
		return invalidImageIdentityArchiveV1()
	}
	b.nodes += nodes
	b.bytes += size
	return nil
}

func (b *imageDestinationBudgetV1) entry(header *tar.Header, name string) (imageDestinationNodeV1, error) {
	if len(header.Linkname) > 4096 || strings.ContainsAny(header.Linkname, "\x00\\") {
		return imageDestinationNodeV1{}, invalidImageIdentityArchiveV1()
	}
	base := path.Base(name)
	if strings.HasPrefix(base, ".wh.") && (header.Typeflag != tar.TypeReg || header.Size != 0 || base == ".wh.") {
		return imageDestinationNodeV1{}, invalidImageIdentityArchiveV1()
	}
	if base == ".wh.." || base == ".wh..." {
		return imageDestinationNodeV1{}, invalidImageIdentityArchiveV1()
	}
	if err := b.charge(1, len(name)+len(header.Linkname)); err != nil {
		return imageDestinationNodeV1{}, err
	}
	return imageDestinationNodeV1{name: name, link: header.Linkname, kind: header.Typeflag}, nil
}

type imageDestinationIndexV1 map[string]imageDestinationNodeV1

// remove drops a replaced entry and, for a directory, everything beneath it.
func (index imageDestinationIndexV1) remove(ctx context.Context, name string) error {
	if index[name].kind == tar.TypeDir {
		for candidate := range index {
			if err := ctx.Err(); err != nil {
				return err
			}
			if strings.HasPrefix(candidate, name+"/") {
				delete(index, candidate)
			}
		}
	}
	delete(index, name)
	return ctx.Err()
}

// applyWhiteouts removes lower-layer content in one pass over the index, so its
// work does not grow with the number of markers.
func (index imageDestinationIndexV1) applyWhiteouts(ctx context.Context, entries []imageDestinationNodeV1) error {
	removed, opaque, declared := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, entry := range entries {
		base := path.Base(entry.name)
		switch {
		case base == ".wh..wh..opq":
			opaque[path.Dir(entry.name)] = true
		case strings.HasPrefix(base, ".wh."):
			removed[path.Join(path.Dir(entry.name), base[4:])] = true
		case entry.kind == tar.TypeDir:
			declared[entry.name] = true
		}
	}
	if len(removed) == 0 && len(opaque) == 0 {
		return nil
	}
	// A marker must not traverse a lower file or link. It is unambiguous when
	// this layer itself replaces that ancestor with a directory.
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !strings.HasPrefix(path.Base(entry.name), ".wh.") {
			continue
		}
		for parent := path.Dir(entry.name); parent != "."; parent = path.Dir(parent) {
			if node, exists := index[parent]; exists && node.kind != tar.TypeDir && !declared[parent] {
				return invalidImageIdentityArchiveV1()
			}
		}
	}
	for name := range index {
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "." {
			continue
		}
		gone := removed[name] || opaque["."]
		for parent := path.Dir(name); !gone && parent != "."; parent = path.Dir(parent) {
			gone = removed[parent] || opaque[parent]
		}
		if gone {
			delete(index, name)
		}
	}
	return nil
}

func (index imageDestinationIndexV1) apply(ctx context.Context, entries []imageDestinationNodeV1, budget *imageDestinationBudgetV1) error {
	// Whiteouts affect lower layers, regardless of their position relative to
	// same-layer additions in the tar stream.
	if err := index.applyWhiteouts(ctx, entries); err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if strings.HasPrefix(path.Base(entry.name), ".wh.") {
			continue
		}
		for parent := path.Dir(entry.name); parent != "."; parent = path.Dir(parent) {
			if node, exists := index[parent]; exists && node.kind != tar.TypeDir {
				return invalidImageIdentityArchiveV1()
			}
		}
		if previous, exists := index[entry.name]; exists && (previous.kind != tar.TypeDir || entry.kind != tar.TypeDir) {
			if err := index.remove(ctx, entry.name); err != nil {
				return err
			}
		}
		index[entry.name] = entry
		for parent := path.Dir(entry.name); parent != "."; parent = path.Dir(parent) {
			if _, exists := index[parent]; !exists {
				if err := budget.charge(1, len(parent)); err != nil {
					return err
				}
				index[parent] = imageDestinationNodeV1{name: parent, kind: tar.TypeDir}
			}
		}
	}
	return nil
}

func (index imageDestinationIndexV1) destination(ctx context.Context, target string) (resolved, kind string, content bool, err error) {
	if !path.IsAbs(target) || path.Clean(target) != target || target == "/" || len(target) > 4096 || strings.ContainsAny(target, "\\\x00\r\n\t") {
		return "", "", false, invalidImageIdentityArchiveV1()
	}
	resolved = "/"
	parts := strings.Split(strings.TrimPrefix(target, "/"), "/")
	hops := 0
	for len(parts) != 0 {
		if err := ctx.Err(); err != nil {
			return "", "", false, err
		}
		part := parts[0]
		parts = parts[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if resolved != "/" && index[strings.TrimPrefix(resolved, "/")].kind != tar.TypeDir {
				return "", "", false, invalidImageIdentityArchiveV1()
			}
			resolved = path.Dir(resolved)
			continue
		}
		next := path.Join(resolved, part)
		node, exists := index[strings.TrimPrefix(next, "/")]
		if exists && node.kind == tar.TypeSymlink {
			hops++
			if node.link == "" || hops > 32 || len(resolved)+len(node.link)+len(strings.Join(parts, "/"))+2 > 4096 {
				return "", "", false, invalidImageIdentityArchiveV1()
			}
			if path.IsAbs(node.link) {
				resolved = "/"
			}
			// Resolve each link component before interpreting a later "..".
			parts = append(strings.Split(node.link, "/"), parts...)
			continue
		}
		resolved = next
		if exists && node.kind != tar.TypeDir {
			if len(parts) == 0 {
				return resolved, "non-directory", true, nil
			}
			return "", "", false, invalidImageIdentityArchiveV1()
		}
	}
	if resolved == "/" || len(resolved) > 4096 {
		return "", "", false, invalidImageIdentityArchiveV1()
	}
	name := strings.TrimPrefix(resolved, "/")
	kind = "absent"
	if _, exists := index[name]; exists {
		kind = "directory"
	}
	for candidate, node := range index {
		if err := ctx.Err(); err != nil {
			return "", "", false, err
		}
		if strings.HasPrefix(candidate, name+"/") && node.kind != tar.TypeDir {
			return resolved, kind, true, nil
		}
	}
	return resolved, kind, false, nil
}
