package model

import (
	"fmt"
	"net/url"
	"slices"
	"testing"

	"codeberg.org/git-pages/git-pages/src/names"
	"codeberg.org/git-pages/go-redirects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRedirectValidation(t *testing.T) {
	require.EqualError(t, validateRedirectRule(names.IndexProject, &redirects.Rule{
		From:   "\x01",
		To:     "/",
		Status: 301,
	}), "malformed 'from' URL")

	require.EqualError(t, validateRedirectRule(names.IndexProject, &redirects.Rule{
		From:   "/",
		To:     "\x01",
		Status: 301,
	}), "malformed 'to' URL")

	require.EqualError(t, validateRedirectRule(names.IndexProject, &redirects.Rule{
		From:   "https://example.org",
		To:     "/",
		Status: 301,
	}), "'from' URL must not include a scheme")

	require.EqualError(t, validateRedirectRule(names.IndexProject, &redirects.Rule{
		From:   "foo",
		To:     "//example.org",
		Status: 301,
	}), "'from' URL path must start with a /")

	require.EqualError(t, validateRedirectRule(names.IndexProject, &redirects.Rule{
		From:   "foo",
		To:     "/",
		Status: 301,
	}), "'from' URL path must start with a /")

	require.EqualError(t, validateRedirectRule(names.IndexProject, &redirects.Rule{
		From:   "/*/foo",
		To:     "/",
		Status: 301,
	}), "splat * must be its own final segment of the path")

	require.EqualError(t, validateRedirectRule(names.IndexProject, &redirects.Rule{
		From:   "/",
		To:     "https://example.org/",
		Status: 200,
	}), "'to' URL may only include a hostname for 3xx status rules")

	require.EqualError(t, validateRedirectRule(names.IndexProject, &redirects.Rule{
		From:   "/",
		To:     "foo/bar",
		Status: 200,
	}), "'to' URL path must start with a / for non-3xx status rules")

	require.NoError(t, validateRedirectRule(names.IndexProject, &redirects.Rule{
		From:   "/",
		To:     "https://example.org/",
		Status: 301,
	}))

	require.NoError(t, validateRedirectRule(names.IndexProject, &redirects.Rule{
		From:   "//example.com/",
		To:     "https://example.org/",
		Status: 301,
	}))

	for _, status := range []int{200, 404} {
		require.NoError(t, validateRedirectRule(names.IndexProject, &redirects.Rule{
			From:   "/*",
			To:     "/index.html",
			Status: status,
		}))
	}

	require.EqualError(t, validateRedirectRule(names.IndexProject, &redirects.Rule{
		From:   "/",
		To:     "/",
		Status: 444,
	}), fmt.Sprintf("rule cannot use status %d: must be in %v", 444, allowedRedirectsHTTPStatuses))

	require.EqualError(t, validateRedirectRule(names.IndexProject, &redirects.Rule{
		From:   "/",
		To:     "/",
		Status: 301,
		Params: redirects.Params{
			"param": "val",
		},
	}), "rules with parameters are not supported")

	projectName, err := names.ParseProject("proj")
	require.NoError(t, err)

	require.EqualError(t, validateRedirectRule(projectName, &redirects.Rule{
		From:   "/proj/",
		To:     "/foo",
		Status: 200,
	}), "'to' URL must start with '/proj/' for a 200 status rule")

	require.NoError(t, validateRedirectRule(projectName, &redirects.Rule{
		From:   "/proj/",
		To:     "/proj/foo",
		Status: 200,
	}))
}

func TestApplyRedirectRules(t *testing.T) {
	rules := []redirects.Rule{
		{
			From:   "/301",
			To:     "/index.html",
			Status: 301,
		},
		{
			From:   "/200",
			To:     "/index.html",
			Status: 200,
		},
		{
			From:   "/200force",
			To:     "/index.html",
			Status: 200,
			Force:  true,
		},
		{
			From:   "http://host1.org",
			To:     "https://host1.org",
			Status: 301,
		},
		{
			From:   "//example.net/*",
			To:     "//example.org/:splat",
			Status: 307,
		},
		{
			From:   "/foo/bar/*",
			To:     "/meow/:splat",
			Status: 302,
		},
		{
			From:   "/forced",
			To:     "/forced2",
			Status: 301,
			Force:  true,
		},
	}

	var fromURL, toURL *url.URL
	var index int
	var status int

	fromURL = must(url.Parse("https://example.org/301"))
	index, toURL, status = applyRedirectRules(slices.Values(rules), RedirectNormal, fromURL)
	assert.Equal(t, 0, index)
	assert.Equal(t, "https://example.org/index.html", toURL.String())
	assert.Equal(t, 301, status)

	fromURL = must(url.Parse("https://example.org/200"))
	index, toURL, status = applyRedirectRules(slices.Values(rules), RedirectNormal, fromURL)
	assert.Equal(t, 1, index)
	assert.Equal(t, "https://example.org/index.html", toURL.String())
	assert.Equal(t, 200, status)

	fromURL = must(url.Parse("https://example.org/200"))
	index, toURL, status = applyRedirectRules(slices.Values(rules), RedirectForce, fromURL)
	assert.Equal(t, -1, index)
	assert.Nil(t, toURL)
	assert.Equal(t, 0, status)

	for _, mode := range []RedirectMode{RedirectAny, RedirectForce} {
		fromURL = must(url.Parse("https://example.org/200force"))
		index, toURL, status = applyRedirectRules(slices.Values(rules), mode, fromURL)
		assert.Equal(t, 2, index)
		assert.Equal(t, "https://example.org/index.html", toURL.String())
		assert.Equal(t, 200, status)
	}

	fromURL = must(url.Parse("http://host1.org"))
	index, toURL, status = applyRedirectRules(slices.Values(rules), RedirectNormal, fromURL)
	assert.Equal(t, 3, index)
	assert.Equal(t, "https://host1.org/", toURL.String())
	assert.Equal(t, 301, status)

	fromURL = must(url.Parse("https://host1.org"))
	index, toURL, status = applyRedirectRules(slices.Values(rules), RedirectNormal, fromURL)
	assert.Equal(t, -1, index)
	assert.Nil(t, toURL)
	assert.Equal(t, 0, status)

	fromURL = must(url.Parse("https://host2.org"))
	index, toURL, status = applyRedirectRules(slices.Values(rules), RedirectNormal, fromURL)
	assert.Equal(t, -1, index)
	assert.Nil(t, toURL)
	assert.Equal(t, 0, status)

	fromURL = must(url.Parse("https://example.net/foo"))
	index, toURL, status = applyRedirectRules(slices.Values(rules), RedirectNormal, fromURL)
	assert.Equal(t, 4, index)
	assert.Equal(t, "https://example.org/foo", toURL.String())
	assert.Equal(t, 307, status)

	fromURL = must(url.Parse("https://meow.org/foo"))
	index, toURL, status = applyRedirectRules(slices.Values(rules), RedirectNormal, fromURL)
	assert.Equal(t, -1, index)
	assert.Nil(t, toURL)
	assert.Equal(t, 0, status)

	// XXX: is this even the right behavior? see also _headers tests
	fromURL = must(url.Parse("https://meow.org/foo/bar"))
	index, toURL, status = applyRedirectRules(slices.Values(rules), RedirectNormal, fromURL)
	assert.Equal(t, 5, index)
	assert.Equal(t, "/meow", toURL.Path)
	assert.Equal(t, 302, status)

	fromURL = must(url.Parse("https://meow.org/foo/bar/baz"))
	index, toURL, status = applyRedirectRules(slices.Values(rules), RedirectNormal, fromURL)
	assert.Equal(t, 5, index)
	assert.Equal(t, "/meow/baz", toURL.Path)
	assert.Equal(t, 302, status)
}

func TestLintRedirects(t *testing.T) {
	t.Run("index/lintErr", func(t *testing.T) {
		proj := names.IndexProject
		m := NewManifest()
		m.InsertEntry("foo", NewFileEntry([]byte{}, "").Entry)
		m.SetRedirects(proj, []redirects.Rule{
			{
				From:   "/foo",
				To:     "/bar",
				Status: 301,
			},
		})
		m.lintRedirects(proj)
		assert.Equal(t, []Problem{
			{
				Context: "_redirects#1",
				Cause:   `rule shadowed by file "foo"; remove the file or use a 301! forced redirect instead`,
			},
		}, slices.Collect(m.IterProblems()))
	})

	t.Run("index/lintOk", func(t *testing.T) {
		proj := names.IndexProject
		m := NewManifest()
		m.InsertEntry("foo", NewFileEntry([]byte{}, "").Entry)
		m.SetRedirects(proj, []redirects.Rule{
			{
				From:   "/foo",
				To:     "/bar",
				Status: 301,
				Force:  true,
			},
		})
		m.lintRedirects(proj)
		assert.Empty(t, slices.Collect(m.IterProblems()))
	})

	t.Run("proj/lintOk", func(t *testing.T) {
		proj := must(names.ParseProject("proj"))
		m := NewManifest()
		m.InsertEntry("foo", NewDirEntry())
		m.SetRedirects(proj, []redirects.Rule{
			{
				From:   "/proj/foo",
				To:     "/proj/bar",
				Status: 301,
			},
		})
		m.lintRedirects(proj)
		assert.Equal(t, []Problem{
			{
				Context: "_redirects#1",
				Cause:   `rule shadowed by directory "foo"; remove the directory or use a 301! forced redirect instead`,
			},
		}, slices.Collect(m.IterProblems()))
	})

	t.Run("index/lintOk", func(t *testing.T) {
		proj := must(names.ParseProject("proj"))
		m := NewManifest()
		m.InsertEntry("foo", NewDirEntry())
		m.SetRedirects(proj, []redirects.Rule{
			{
				From:   "/proj/foo",
				To:     "/proj/bar",
				Status: 301,
				Force:  true,
			},
		})
		m.lintRedirects(proj)
		assert.Empty(t, slices.Collect(m.IterProblems()))
	})

	t.Run("finish", func(t *testing.T) {
		m := NewManifest()
		m.InsertEntry("foo", NewDirEntry())
		m.SetRedirects(names.IndexProject, []redirects.Rule{
			{
				From:   "/foo",
				To:     "/bar",
				Status: 301,
			},
		})
		m.Finish(t.Context(), names.IndexProject, &HeadersPolicy{})
		assert.NotEmpty(t, slices.Collect(m.IterProblems()))
	})
}
