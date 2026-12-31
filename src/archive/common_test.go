package archive

import (
	"net/http"
	"testing"

	"codeberg.org/git-pages/git-pages/src/model"
	"codeberg.org/git-pages/git-pages/src/names"
	"codeberg.org/git-pages/go-headers"
	"codeberg.org/git-pages/go-redirects"
)

var testHeadersPolicy = &model.HeadersPolicy{
	AllowHeaders: []string{"Meow"},
}

func doTestArchiveRoundtrip(t *testing.T, assertRoundtrip func(t *testing.T, m model.Manifest)) {
	t.Run("empty", func(t *testing.T) {
		m := model.NewManifest()
		assertRoundtrip(t, m)
	})

	t.Run("comment", func(t *testing.T) {
		m := model.NewManifest()
		m.SetComment("meow")
		assertRoundtrip(t, m)
	})

	t.Run("dir", func(t *testing.T) {
		m := model.NewManifest()
		m.InsertEntry("foo",
			model.NewDirEntry())
		assertRoundtrip(t, m)
	})

	t.Run("file", func(t *testing.T) {
		m := model.NewManifest()
		m.InsertEntry("index.html",
			model.NewFileEntry([]byte("<!DOCTYPE html>"), "index.html").Entry)
		assertRoundtrip(t, m)
	})

	t.Run("dir/file", func(t *testing.T) {
		m := model.NewManifest()
		m.InsertEntry("index.html",
			model.NewFileEntry([]byte("<!DOCTYPE html>"), "index.html").Entry)
		m.InsertEntry("foo",
			model.NewDirEntry())
		m.InsertEntry("foo/bar.txt",
			model.NewFileEntry([]byte("meow"), "bar.txt").Entry)
		assertRoundtrip(t, m)
	})

	t.Run("symlink", func(t *testing.T) {
		m := model.NewManifest()
		m.InsertEntry("index.html",
			model.NewFileEntry([]byte("<!DOCTYPE html>"), "index.html").Entry)
		m.InsertEntry("index2.html",
			model.NewSymlinkEntry("index.html").Entry)
		assertRoundtrip(t, m)
	})

	t.Run("redirects", func(t *testing.T) {
		m := model.NewManifest()
		m.SetRedirects(names.IndexProject, []redirects.Rule{
			{
				From:   "/foo",
				To:     "/bar",
				Status: 307,
				Force:  true,
			},
		})
		assertRoundtrip(t, m)
	})

	t.Run("headers", func(t *testing.T) {
		m := model.NewManifest()
		m.SetHeaders(testHeadersPolicy, []headers.Rule{
			{
				Path:    "/index.html",
				Headers: http.Header{"Meow": []string{"miau"}},
			},
		})
		assertRoundtrip(t, m)
	})
}
