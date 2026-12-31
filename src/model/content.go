package model

import (
	"mime"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
)

const gitPagesMediaType = "text/vnd.git-pages"

// ContentType represents a content type value per RFC 2183.
type ContentType string

// DetectContentType guesses content type from path extension or file data.
// See [mime.TypeByExtension] and [http.DetectContentType].
// Note that return value may depend on the MIME type database installed globally.
func DetectContentType(data []byte, path string) ContentType {
	// These should be kept uncompressed and out of backing storage.
	if slices.Contains([]string{RedirectsFileName, HeadersFileName}, path) {
		return ContentType(gitPagesMediaType)
	}
	// Same algorithm as http.ServeContent.
	contentType := mime.TypeByExtension(filepath.Ext(path))
	if contentType == "" {
		contentType = http.DetectContentType(data[:min(512, len(data))])
	}
	return ContentType(contentType)
}

// IsValid checks whether the content type value is valid. The empty value is the only invalid value.
func (ct ContentType) IsValid() bool {
	return ct != ""
}

// String returns the raw representation.
func (ct ContentType) String() string {
	return string(ct)
}

// MediaType extracts the media type value using [mime.ParseMediaType].
func (ct ContentType) MediaType() MediaType {
	mediaType, _, _ := mime.ParseMediaType(ct.String())
	return MediaType(mediaType)
}

// MediaType represents a media type value per RFC 1521.
type MediaType string

// String returns the raw representation.
func (mt MediaType) String() string {
	return string(mt)
}

// IsRandomAccess returns whether the user agent is likely to issue Content-Range requests when
// accessing a file with this media type.
func (mt MediaType) IsRandomAccess() bool {
	typePart, subTypePart, _ := strings.Cut(string(mt), "/")
	switch {
	case slices.Contains([]string{"video", "audio"}, typePart):
		return true
	case typePart == "application" && slices.Contains([]string{"pdf"}, subTypePart):
		return true
	case mt.IsGitPagesSpecial():
		return true
	default:
		return false
	}
}

// IsGitPagesSpecial returns whether a file with this media type should be kept out of normal
// processing and storage.
func (mt MediaType) IsGitPagesSpecial() bool {
	return mt == gitPagesMediaType
}
