package model

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"codeberg.org/git-pages/git-pages/src/names"
	"codeberg.org/git-pages/go-headers"
	"codeberg.org/git-pages/go-redirects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func assertFileEntryData(t *testing.T, data string, entry Entry) {
	t.Helper()
	file := entry.AsFile()
	assert.NotNil(t, file)
	reader, err := file.Read(t.Context(), NopBlobStorage{}, Encoding_Identity)
	require.NoError(t, err)
	byteData, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Equal(t, data, string(byteData))
}

func TestProblem(t *testing.T) {
	p := &Problem{Context: "/index.html", Cause: "not found"}
	assert.Equal(t, "/index.html: not found", p.Error())
}

func TestManifestBasic(t *testing.T) {
	m := NewManifest()
	assert.NotNil(t, m.Proto())

	m = Manifest{}
	assert.Panics(t, func() { m.MustValid() })
}

func TestManifestSource(t *testing.T) {
	m := NewManifest()
	assert.Nil(t, m.Source().RepoURL)
	assert.Empty(t, m.Source().Branch)
	assert.Empty(t, m.Source().Commit.IsValid())

	repoURL, err := url.Parse("https://example.org")
	require.NoError(t, err)
	commit, err := GitObjectIDFromHex("208751a71693182c815d92c26c7d52aa91640423")
	require.NoError(t, err)
	m.SetSource(Source{
		RepoURL: repoURL,
		Branch:  "main",
		Commit:  commit,
	})

	assert.Equal(t, repoURL, m.Source().RepoURL)
	assert.Equal(t, "main", m.Source().Branch)
	assert.Equal(t, commit, m.Source().Commit)
}

func TestManifestComment(t *testing.T) {
	m := NewManifest()
	assert.Empty(t, m.Comment())
	m.SetComment("meow")
	assert.Equal(t, "meow", m.Comment())
}

func TestManifestExpiresAt(t *testing.T) {
	someTime := time.Now().UTC().Add(time.Hour)

	m := NewManifest()
	assert.Nil(t, m.ExpiresAt())
	m.SetExpiresAt(&someTime)
	assert.Equal(t, &someTime, m.ExpiresAt())
	m.SetExpiresAt(nil)
	assert.Nil(t, m.ExpiresAt())

	assert.Panics(t, func() { m.SetExpiresAt(&time.Time{}) })
	m.proto.ExpiresAt = timestamppb.New(time.Time{})
	assert.Panics(t, func() { m.ExpiresAt() })
}

func TestManifestCorrupted(t *testing.T) {
	m := NewManifest()
	assert.Empty(t, m.Corrupted())
	m.SetCorrupted()
	assert.True(t, m.Corrupted())
}

func TestManifestProblems(t *testing.T) {
	m := NewManifest()
	assert.Empty(t, slices.Collect(m.IterProblems()))
	assert.False(t, m.HasProblems(ProblemScope_All))
	require.NoError(t, m.EscalateProblems(ProblemScope_All))

	m.AddProblem(Problem{"manifest", "incomplete"})
	m.AddFileProblem("index.html", "missing")
	m.AddRuleProblem("_redirects", 0, "broken")
	assert.Equal(t, []Problem{
		Problem{"manifest", "incomplete"},
		Problem{"/index.html", "missing"},
		Problem{"_redirects#1", "broken"},
	}, slices.Collect(m.IterProblems()))

	assert.True(t, m.HasProblems(ProblemScope_All))
	err := m.EscalateProblems(ProblemScope_All)
	require.EqualError(t, err, "3 escalated problems")
	var errEscalatedProblems EscalatedProblemsError
	require.ErrorAs(t, err, &errEscalatedProblems)
	assert.Equal(t, slices.Collect(m.IterProblems()),
		slices.Collect(errEscalatedProblems.IterProblems()))

	assert.Empty(t, slices.Collect(m.IterProblemsScope(ProblemScope_None)))
	assert.False(t, m.HasProblems(ProblemScope_None))
	require.NoError(t, m.EscalateProblems(ProblemScope_None))
}

func TestManifestEntry(t *testing.T) {
	m := NewManifest()
	assert.True(t, m.IsEmpty())

	rootDir := m.GetEntry("")
	assert.True(t, rootDir.IsValid())

	expect := map[string]Entry{
		"": rootDir,
	}
	assert.Equal(t, expect, maps.Collect(m.IterEntries(IterEntries_External)))
	assert.Equal(t, expect, maps.Collect(m.IterEntries(IterEntries_Internal)))

	indexEntry := NewFileEntry([]byte("meow"), "index.html")
	m.InsertEntry("index.html", indexEntry.Entry)
	assert.False(t, m.IsEmpty())
	expect = map[string]Entry{
		"":           rootDir,
		"index.html": indexEntry.Entry,
	}
	assert.Equal(t, expect, maps.Collect(m.IterEntries(IterEntries_External)))
	assert.Equal(t, expect, maps.Collect(m.IterEntries(IterEntries_Internal)))

	m.RemoveEntry("index.html")
	assert.True(t, m.IsEmpty())
	assert.False(t, m.GetEntry("index.html").IsValid())
}

func TestManifestEntryDeterminism(t *testing.T) {
	m := NewManifest()
	m.InsertEntry("abc.txt", NewFileEntry([]byte("abc"), "").Entry)
	m.InsertEntry("def.txt", NewFileEntry([]byte("def"), "").Entry)

	for range 10 {
		keys1 := []string{}
		for name, _ := range m.IterEntries(IterEntries_External) {
			keys1 = append(keys1, name)
		}
		keys2 := []string{}
		for name, _ := range m.IterEntries(IterEntries_External) {
			keys2 = append(keys2, name)
		}
		assert.Equal(t, keys1, keys2)
	}
}

func TestManifestEntryOrder(t *testing.T) {
	m := NewManifest()
	m.InsertEntry("b/c.txt", NewFileEntry([]byte("def"), "").Entry)
	m.InsertEntry("a.txt", NewFileEntry([]byte("abc"), "").Entry)
	m.InsertEntry("b", NewDirEntry())

	keys := []string{}
	for name, _ := range m.IterEntries(IterEntries_External) {
		keys = append(keys, name)
	}
	assert.Equal(t, []string{"", "a.txt", "b", "b/c.txt"}, keys,
		"Keys must be sorted in depth-first pre-order")
}

func TestManifestEntryClear(t *testing.T) {
	m := NewManifest()
	m.InsertEntry("a.txt", NewFileEntry([]byte("abc"), "").Entry)
	m.InsertEntry("b", NewDirEntry())

	m.ClearEntries()
	assert.Empty(t, maps.Collect(m.IterEntries(IterEntries_External)))
}

func TestManifestEntryPathErrors(t *testing.T) {
	m := NewManifest()
	entry := NewDirEntry()

	assert.PanicsWithError(t, "path cannot be absolute", func() {
		m.InsertEntry("/foo", entry)
	})
	assert.PanicsWithError(t, "invalid path segment \".\"", func() {
		m.InsertEntry("./foo", entry)
	})
	assert.PanicsWithError(t, "invalid path segment \"..\"", func() {
		m.InsertEntry("foo/../bar", entry)
	})
	assert.PanicsWithError(t, "invalid entry", func() {
		m.InsertEntry("foo", Entry{})
	})
}

func TestManifestRedirects(t *testing.T) {
	m := NewManifest()

	rootDir := m.GetEntry("")
	assert.True(t, rootDir.IsValid())

	m.SetRedirects(names.IndexProject, []redirects.Rule{
		redirects.Rule{
			From:   "/index.html",
			To:     "https://example.org",
			Status: 301,
		},
	})
	assert.False(t, m.IsEmpty())
	assert.Equal(t, map[string]Entry{
		"": rootDir,
	}, maps.Collect(m.IterEntries(IterEntries_External)))
	internalMap := maps.Collect(m.IterEntries(IterEntries_Internal))
	assert.Equal(t, []string{
		"",
		"_redirects",
	}, slices.Sorted(maps.Keys(internalMap)))
	assertFileEntryData(t, "/index.html https://example.org 301\n", internalMap["_redirects"])

	assert.Equal(t, []redirects.Rule{
		redirects.Rule{
			From:   "/index.html",
			To:     "https://example.org",
			Status: 301,
		},
	}, slices.Collect(m.IterRedirects()))
}

func TestManifestRedirectsProblem(t *testing.T) {
	m := NewManifest()
	m.SetRedirects(names.IndexProject, []redirects.Rule{
		redirects.Rule{
			From:   "invalid",
			Status: 301,
		},
		redirects.Rule{
			From:   "https://foo",
			To:     "/bar",
			Status: 200,
		},
	})
	assert.Equal(t, []Problem{
		Problem{"_redirects#1", "\"invalid  301\": 'from' URL path must start with a /"},
		Problem{"_redirects#2", "\"https://foo /bar 200\": 'from' URL must not include a scheme"},
	}, slices.Collect(m.IterProblems()))
}

func TestManifestRedirectsFile(t *testing.T) {
	t.Run("ok", func(t *testing.T) {
		m := NewManifest()
		m.InsertEntry("_redirects",
			NewFileEntry([]byte("/foo /bar 307\n"), "_redirects").Entry)

		err := m.Finish(t.Context(), names.IndexProject, &HeadersPolicy{})
		require.NoError(t, err)
		assert.Equal(t, []redirects.Rule{
			redirects.Rule{
				From:   "/foo",
				To:     "/bar",
				Status: 307,
			},
		}, slices.Collect(m.IterRedirects()))
	})

	t.Run("errSyntax", func(t *testing.T) {
		m := NewManifest()
		m.InsertEntry("_redirects",
			NewFileEntry([]byte("hue hue hue\n"), "_redirects").Entry)

		err := m.Finish(t.Context(), names.IndexProject, &HeadersPolicy{})
		require.NoError(t, err)
		assert.Empty(t, slices.Collect(m.IterRedirects()))
		assert.Equal(t, []Problem{
			Problem{Context: "/_redirects", Cause: `syntax error: parsing status "hue": strconv.Atoi: parsing "hue": invalid syntax`},
		}, slices.Collect(m.IterProblems()))
	})

	t.Run("errMode", func(t *testing.T) {
		m := NewManifest()
		m.InsertEntry("_redirects",
			NewDirEntry())

		err := m.Finish(t.Context(), names.IndexProject, &HeadersPolicy{})
		require.NoError(t, err)
		assert.Empty(t, slices.Collect(m.IterRedirects()))
		assert.Equal(t, []Problem{
			Problem{Context: "/_redirects", Cause: "not a regular file"},
		}, slices.Collect(m.IterProblems()))
	})
}

func TestManifestHeaders(t *testing.T) {
	m := NewManifest()

	rootDir := m.GetEntry("")
	assert.True(t, rootDir.IsValid())

	policy := &HeadersPolicy{
		AllowHeaders:   []string{"Meow"},
		AllowBasicAuth: true,
	}

	assert.False(t, m.HasBasicAuth())
	m.SetHeaders(policy, []headers.Rule{
		headers.Rule{
			Path: "/index.html",
			Headers: http.Header{
				"Meow": []string{"yes"},
			},
		},
		headers.Rule{
			Path: "/protected",
			Headers: http.Header{
				"Basic-Auth": []string{"foo:bar   meow:meow"},
			},
		},
		headers.Rule{
			Path: "/protected/never",
			Headers: http.Header{
				"Basic-Auth": []string{},
			},
		},
	})
	assert.Equal(t, map[string]Entry{
		"": rootDir,
	}, maps.Collect(m.IterEntries(IterEntries_External)))
	internalMap := maps.Collect(m.IterEntries(IterEntries_Internal))
	assert.Equal(t, []string{
		"",
		"_headers",
	}, slices.Sorted(maps.Keys(internalMap)))
	assertFileEntryData(t,
		"/index.html\n"+
			"\tMeow: yes\n"+
			"/protected\n"+
			"/protected/never\n",
		internalMap["_headers"])
	assert.True(t, m.HasBasicAuth())

	assert.Equal(t, []headers.Rule{
		headers.Rule{
			Path: "/index.html",
			Headers: http.Header{
				"Meow": []string{"yes"},
			},
		},
		headers.Rule{
			Path:    "/protected",
			Headers: http.Header{},
		},
		headers.Rule{
			Path:    "/protected/never",
			Headers: http.Header{},
		},
	}, slices.Collect(m.IterHeaders()))
	assert.Equal(t, []BasicAuthRule{
		BasicAuthRule{
			Path: "/protected",
			Credentials: []BasicCredential{
				BasicCredential{
					Username: "foo",
					Password: "bar",
				},
				BasicCredential{
					Username: "meow",
					Password: "meow",
				},
			},
		},
		BasicAuthRule{
			Path:        "/protected/never",
			Credentials: []BasicCredential{},
		},
	}, slices.Collect(m.IterBasicAuth()))
}

func TestManifestHeadersProblem(t *testing.T) {
	t.Run("policy", func(t *testing.T) {
		m := NewManifest()
		m.SetHeaders(&HeadersPolicy{}, []headers.Rule{
			headers.Rule{
				Path: "/index.html",
				Headers: http.Header{
					"Meow": []string{"yes"},
				},
			},
			headers.Rule{
				Path: "/protected",
				Headers: http.Header{
					"Basic-Auth": []string{"foo:bar"},
				},
			},
		})
		assert.Equal(t, []Problem{
			Problem{"_headers#1", "\"/index.html\": rule sets header \"Meow\" (not allowlisted)"},
			Problem{"_headers#2", "\"/protected\": rule sets header \"Basic-Auth\" (forbidden by policy)"},
		}, slices.Collect(m.IterProblems()))
	})

	t.Run("syntax", func(t *testing.T) {
		m := NewManifest()
		m.SetHeaders(&HeadersPolicy{AllowBasicAuth: true}, []headers.Rule{
			headers.Rule{
				Path: "/protected",
				Headers: http.Header{
					"Basic-Auth": []string{"mistake"},
				},
			},
		})
		assert.Equal(t, []Problem{
			Problem{Context: "_headers#1", Cause: "\"/protected\": malformed Basic-Auth credential"},
		}, slices.Collect(m.IterProblems()))
	})
}

func TestManifestHeadersFile(t *testing.T) {
	t.Run("ok", func(t *testing.T) {
		m := NewManifest()
		m.InsertEntry("_headers",
			NewFileEntry([]byte("/index.html\n\tMeow: miau\n"), "_headers").Entry)

		err := m.Finish(t.Context(), names.IndexProject, &HeadersPolicy{
			AllowHeaders: []string{"Meow"},
		})
		require.NoError(t, err)
		assert.Equal(t, []headers.Rule{
			headers.Rule{
				Path: "/index.html",
				Headers: http.Header{
					"Meow": []string{"miau"},
				},
			},
		}, slices.Collect(m.IterHeaders()))
	})

	t.Run("errSyntax", func(t *testing.T) {
		m := NewManifest()
		m.InsertEntry("_headers",
			NewFileEntry([]byte("hue hue hue\n\thue"), "_headers").Entry)

		err := m.Finish(t.Context(), names.IndexProject, &HeadersPolicy{
			AllowHeaders: []string{"Meow"},
		})
		require.NoError(t, err)
		assert.Empty(t, slices.Collect(m.IterHeaders()))
		assert.Equal(t, []Problem{
			Problem{Context: "/_headers", Cause: `syntax error: header line without separator: "\thue"`},
		}, slices.Collect(m.IterProblems()))
	})

	t.Run("errMode", func(t *testing.T) {
		m := NewManifest()
		m.InsertEntry("_headers",
			NewDirEntry())

		err := m.Finish(t.Context(), names.IndexProject, &HeadersPolicy{
			AllowHeaders: []string{"Meow"},
		})
		require.NoError(t, err)
		assert.Empty(t, slices.Collect(m.IterHeaders()))
		assert.Equal(t, []Problem{
			Problem{Context: "/_headers", Cause: "not a regular file"},
		}, slices.Collect(m.IterProblems()))
	})
}

func TestManifestIterBreak(t *testing.T) {
	t.Run("IterEntries", func(t *testing.T) {
		m := NewManifest()
		m.InsertEntry("dir", NewDirEntry())
		for name, _ := range m.IterEntries(IterEntries_External) {
			if name == "dir" {
				break
			}
		}
	})

	t.Run("IterEntries/IterRedirects", func(t *testing.T) {
		m := NewManifest()
		m.SetRedirects(names.IndexProject, []redirects.Rule{{
			From:   "/",
			To:     "/index.html",
			Status: 301,
		}})
		for name, _ := range m.IterEntries(IterEntries_Internal) {
			if name == "_redirects" {
				break
			}
		}
		for range m.IterRedirects() {
			break
		}
	})

	t.Run("IterEntries/_headers", func(t *testing.T) {
		m := NewManifest()
		m.SetHeaders(&HeadersPolicy{
			AllowHeaders: []string{"Meow"},
		}, []headers.Rule{{
			Path:    "/meow",
			Headers: http.Header{"Meow": []string{"meow"}},
		}})
		for name, _ := range m.IterEntries(IterEntries_Internal) {
			if name == "_headers" {
				break
			}
		}
		for range m.IterHeaders() {
			break
		}
	})

	t.Run("IterBasicAuth", func(t *testing.T) {
		m := NewManifest()
		m.SetHeaders(&HeadersPolicy{
			AllowBasicAuth: true,
		}, []headers.Rule{{
			Path:    "/",
			Headers: http.Header{"Basic-Auth": []string{"meow:meow"}},
		}})
		for range m.IterBasicAuth() {
			break
		}
	})

	t.Run("IterProblems", func(t *testing.T) {
		m := NewManifest()
		m.AddProblem(Problem{"where", "what"})
		for range m.IterProblems() {
			break
		}
	})
}

func TestManifestIndexByGitHash(t *testing.T) {
	m := NewManifest()

	indexEntry := NewFileEntryExplicit(
		[]byte("<!DOCTYPE html>"), ContentType("text/html"), GitObjectFormat_SHA1).Entry
	m.InsertEntry("index.html", indexEntry)

	barEntry := NewFileEntryExplicit(
		[]byte("huge"), ContentType("text/plain"), GitObjectFormat_SHA1).Entry
	m.InsertEntry("foo", NewDirEntry())
	m.InsertEntry("foo/bar.txt", barEntry)

	index := m.IndexByGitHash()
	assert.Equal(t, map[GitObjectID]Entry{
		must(GitObjectIDFromHex("763b0739be64c36e62e7aa7d60efa355a4566af7")): indexEntry,
		must(GitObjectIDFromHex("df968c33850d9e206e7510324f67a7b391216d8e")): barEntry,
	}, index)
}

func TestManifestCompare(t *testing.T) {
	m1 := NewManifest()
	m2 := NewManifest()
	m1.SetComment("foo")
	m2.SetComment("foo")
	assert.True(t, EqualManifest(m1, m2))
	m2.SetComment("bar")
	assert.False(t, EqualManifest(m1, m2))
}

func TestManifestEncoding(t *testing.T) {
	m1 := NewManifest()

	indexEntry := NewFileEntryExplicit(
		[]byte("<!DOCTYPE html>"), ContentType("text/html"), GitObjectFormat_SHA1).Entry
	m1.InsertEntry("index.html", indexEntry)

	data1 := m1.Encode()
	data2 := m1.Encode()
	assert.Equal(t, data1, data2, "Encode determinism")

	m2, err := DecodeManifest(data1)
	require.NoError(t, err)
	assert.True(t, EqualManifest(m1, m2))
}

func TestManifestJSON(t *testing.T) {
	m := NewManifest()
	m.SetComment("meow")

	data := m.EncodeJSON()
	var value struct {
		Comment string
	}
	json.Unmarshal(data, &value)
	assert.Equal(t, "meow", value.Comment)
}

func TestManifestStatistucs(t *testing.T) {
	blobs := NewMockBlobStorageWith(256)
	m := NewManifest()

	entry1 := NewFileEntry([]byte("meow"), "")
	require.NoError(t, entry1.Store(t.Context(), blobs))
	m.InsertEntry("entry1", entry1.Entry)

	entry2 := NewFileEntry(bytes.Repeat([]byte("meow"), 16), "")
	require.NoError(t, entry2.Store(t.Context(), blobs))
	m.InsertEntry("entry2", entry2.Entry)

	externalData := make([]byte, 1024)
	_, err := rand.NewChaCha8([32]byte{}).Read(externalData)
	require.NoError(t, err)

	entry3 := NewFileEntry(externalData, "")
	require.NoError(t, entry3.Store(t.Context(), blobs))
	m.InsertEntry("entry3", entry3.Entry)

	err = m.Finish(t.Context(), names.IndexProject, &HeadersPolicy{})
	require.NoError(t, err)
	assert.Equal(t, Statistics{
		OriginalSize: entry1.Size() + entry2.Size() + entry3.Size(),
		EncodedSize:  entry1.EncodedSize() + entry2.EncodedSize() + entry3.EncodedSize(),
		StoredSize:   entry3.EncodedSize(),
	}, m.Statistics())
}

func TestCopyManifest(t *testing.T) {
	m1 := NewManifest()
	m1.SetComment("foo")
	m2 := CopyManifest(m1)
	assert.Equal(t, "foo", m2.Comment())
	m2.SetComment("bar")
	assert.Equal(t, "foo", m1.Comment())
}
