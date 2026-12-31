package model

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"codeberg.org/git-pages/go-headers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHeaderValidation(t *testing.T) {
	require.EqualError(t, validateHeaderRule(&HeadersPolicy{}, &headers.Rule{
		Path:    "\x01",
		Headers: http.Header{},
	}), "malformed path")

	require.EqualError(t, validateHeaderRule(&HeadersPolicy{}, &headers.Rule{
		Path:    "https://example.org",
		Headers: http.Header{},
	}), "path must not contain a scheme")

	require.EqualError(t, validateHeaderRule(&HeadersPolicy{}, &headers.Rule{
		Path:    "index.html",
		Headers: http.Header{},
	}), "path must start with a /")

	require.EqualError(t, validateHeaderRule(&HeadersPolicy{}, &headers.Rule{
		Path:    "/*/index.html",
		Headers: http.Header{},
	}), "splat * must be its own final segment of the path")

	for _, header := range unsafeHeaders {
		require.EqualError(t, validateHeaderRule(&HeadersPolicy{}, &headers.Rule{
			Path:    "/index.html",
			Headers: http.Header{header: []string{"value"}},
		}), fmt.Sprintf("rule sets header %q (fundamentally unsafe)", header))

		header = strings.ToUpper(header)
		require.EqualError(t, validateHeaderRule(&HeadersPolicy{}, &headers.Rule{
			Path:    "/index.html",
			Headers: http.Header{header: []string{"value"}},
		}), fmt.Sprintf("rule sets header %q (fundamentally unsafe)", header))
	}

	require.EqualError(t, validateHeaderRule(&HeadersPolicy{}, &headers.Rule{
		Path:    "/index.html",
		Headers: http.Header{"Meow": []string{"meow"}},
	}), fmt.Sprintf("rule sets header %q (not allowlisted)", "Meow"))

	require.NoError(t, validateHeaderRule(&HeadersPolicy{
		AllowHeaders: []string{"Meow"},
	}, &headers.Rule{
		Path:    "/index.html",
		Headers: http.Header{"Meow": []string{"meow"}},
	}))

	require.NoError(t, validateHeaderRule(&HeadersPolicy{
		AllowHeaders: []string{"Meow"},
	}, &headers.Rule{
		Path:    "/index.html",
		Headers: http.Header{"Meow": []string{"meow"}},
	}), "case matched")

	require.EqualError(t, validateHeaderRule(&HeadersPolicy{}, &headers.Rule{
		Path:    "/index.html",
		Headers: http.Header{"Basic-Auth": []string{"meow:meow"}},
	}), fmt.Sprintf("rule sets header %q (forbidden by policy)", "Basic-Auth"))

	require.NoError(t, validateHeaderRule(&HeadersPolicy{
		AllowBasicAuth: true,
	}, &headers.Rule{
		Path:    "/index.html",
		Headers: http.Header{"Basic-Auth": []string{"meow:meow"}},
	}))
}

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}

func TestApplyHeaderRules(t *testing.T) {
	policy := HeadersPolicy{
		AllowHeaders: []string{"Meow"},
	}
	rules := []headers.Rule{
		{
			Path:    "/index.html",
			Headers: http.Header{"Meow": []string{"1"}},
		},
		{
			Path:    "/multiple",
			Headers: http.Header{"Meow": []string{"2", "3"}},
		},
		{
			Path:    "/forbidden",
			Headers: http.Header{"Not-Meow": []string{"4"}},
		},
		{
			Path:    "/foo/bar/*",
			Headers: http.Header{"Meow": []string{"5"}},
		},
	}

	headers, err := ApplyHeaderRules(&policy, slices.Values(rules),
		mustURL("https://example.org/index.html"))
	require.NoError(t, err)
	assert.Equal(t, http.Header{"Meow": []string{"1"}}, headers)

	headers, err = ApplyHeaderRules(&policy, slices.Values(rules),
		mustURL("https://example.org/multiple"))
	require.NoError(t, err)
	assert.Equal(t, http.Header{"Meow": []string{"2", "3"}}, headers)

	headers, err = ApplyHeaderRules(&policy, slices.Values(rules),
		mustURL("https://example.org/forbidden"))
	require.ErrorIs(t, err, ErrHeaderNotAllowed)
	assert.Nil(t, headers)

	headers, err = ApplyHeaderRules(&policy, slices.Values(rules),
		mustURL("https://example.org/foo"))
	require.NoError(t, err)
	assert.Equal(t, http.Header{}, headers)

	headers, err = ApplyHeaderRules(&policy, slices.Values(rules),
		mustURL("https://example.org/foo/bar"))
	require.NoError(t, err)
	// XXX: is this even the right behavior? see also _redirects tests
	assert.Equal(t, http.Header{"Meow": []string{"5"}}, headers)

	headers, err = ApplyHeaderRules(&policy, slices.Values(rules),
		mustURL("https://example.org/foo/bar/baz"))
	require.NoError(t, err)
	assert.Equal(t, http.Header{"Meow": []string{"5"}}, headers)

	headers, err = ApplyHeaderRules(&policy, slices.Values(rules),
		mustURL("https://example.org/"))
	require.NoError(t, err)
	assert.Equal(t, http.Header{}, headers)
}

func TestApplyBasicAuthRules(t *testing.T) {
	policy := HeadersPolicy{
		AllowBasicAuth: true,
	}
	rules := []BasicAuthRule{
		{
			Path:        "/secret/never",
			Credentials: []BasicCredential{},
		},
		{
			Path: "/secret/*",
			Credentials: []BasicCredential{
				{"user1", "pass1"},
				{"user2", "pass2"},
			},
		},
	}

	request := httptest.NewRequest(http.MethodGet, "https://example.org", nil)
	accessOk, err := ApplyBasicAuthRules(&policy, slices.Values(rules), request)
	require.NoError(t, err)
	assert.True(t, accessOk)

	request = httptest.NewRequest(http.MethodGet, "https://example.org/secret/page", nil)
	request.SetBasicAuth("user1", "pass1")
	accessOk, err = ApplyBasicAuthRules(&policy, slices.Values(rules), request)
	require.NoError(t, err)
	assert.True(t, accessOk)

	request = httptest.NewRequest(http.MethodGet, "https://example.org/secret/page", nil)
	request.SetBasicAuth("user2", "pass2")
	accessOk, err = ApplyBasicAuthRules(&policy, slices.Values(rules), request)
	require.NoError(t, err)
	assert.True(t, accessOk)

	request = httptest.NewRequest(http.MethodGet, "https://example.org/secret/page", nil)
	request.SetBasicAuth("user1", "pass2")
	accessOk, err = ApplyBasicAuthRules(&policy, slices.Values(rules), request)
	require.NoError(t, err)
	assert.False(t, accessOk)

	request = httptest.NewRequest(http.MethodGet, "https://example.org/secret/never", nil)
	request.SetBasicAuth("user1", "pass1")
	accessOk, err = ApplyBasicAuthRules(&policy, slices.Values(rules), request)
	require.NoError(t, err)
	assert.False(t, accessOk)

	request = httptest.NewRequest(http.MethodGet, "https://example.org/secret/page", nil)
	// no basic auth provided
	accessOk, err = ApplyBasicAuthRules(&policy, slices.Values(rules), request)
	require.NoError(t, err)
	assert.False(t, accessOk)

	request = httptest.NewRequest(http.MethodGet, "https://example.org/secret/page", nil)
	request.SetBasicAuth("user", "pass")
	accessOk, err = ApplyBasicAuthRules(&HeadersPolicy{}, slices.Values(rules), request)
	require.ErrorIs(t, err, ErrBasicAuthNotAllowed)
	assert.False(t, accessOk)
}
