package archive

import (
	"path"
	"strings"
)

func cleanArchivePath(p string) string {
	// Strip the leading slash and any extraneous path segments.
	p = strings.TrimPrefix(path.Clean(p), "/")
	if p == "." {
		p = ""
	}
	return p
}
