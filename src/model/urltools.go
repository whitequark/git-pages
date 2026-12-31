package model

import (
	"net/http"
	"net/url"
	"strings"
)

// PathSegments normalizes a path as would be encountered in an URL and splits it into segments.
// Leading slash is trimmed, and trailing slash causes an empty segment to be returned.
func PathSegments(path string) []string {
	return strings.Split(strings.TrimPrefix(path, "/"), "/")
}

// matchURL fills in the host part of the the HTTP request URL and returns it.
func matchURL(r *http.Request) *url.URL {
	return (&url.URL{Host: r.Host}).ResolveReference(r.URL)
}
