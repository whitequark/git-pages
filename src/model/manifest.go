package model

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"codeberg.org/git-pages/git-pages/src/logc"
	"codeberg.org/git-pages/git-pages/src/names"
	"codeberg.org/git-pages/git-pages/src/schema"
	"codeberg.org/git-pages/go-headers"
	"codeberg.org/git-pages/go-redirects"
	"github.com/c2h5oh/datasize"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Source captures the Git repository and objects used to create the manifest.
type Source struct {
	// Repository URL. May be nil.
	RepoURL *url.URL
	// Repository branch. May be empty even if [RepoURL] isn't.
	Branch string
	// Repository commit. May be invalid even if [RepoURL] isn't.
	Commit GitObjectID
}

type Statistics struct {
	// Total size of original representation of every file. Duplicates count multiple times.
	OriginalSize datasize.ByteSize
	// Total size of encoded representation of every file. Duplicates count multiple times.
	EncodedSize datasize.ByteSize
	// Total size of encoded representation of every file. Duplicates and files stored inline
	// in the manifest do not count.
	StoredSize datasize.ByteSize
}

// BasicCredential contains a credential used for basic authorization.
type BasicCredential struct {
	Username string
	Password string
}

// BasicAuthRule contains credentials that apply to an URL pattern.
type BasicAuthRule struct {
	Path        string
	Credentials []BasicCredential
}

// Problem captures diagnostic information related to manifest contents.
type Problem struct {
	// One of:
	//  - /path for problems associated with specific files
	//  - _redirects#N for problems associated with specific redirect rules
	//  - _headers#N for problems associated with specific header rules
	Context string
	// Human-readable description of the cause.
	Cause string
}

// Error returns a description of the issue in the format "<context>: <cause>".
func (p Problem) Error() string {
	return fmt.Sprintf("%s: %s", p.Context, p.Cause)
}

// EscalatedProblemsError is raised by [Manifest.EscalateProblems].
type EscalatedProblemsError struct {
	problems []Problem
}

// Error returns a description of the issue in the format "NNN escalated problems".
func (err EscalatedProblemsError) Error() string {
	return fmt.Sprintf("%d escalated problems", len(err.problems))
}

// IterProblems
func (err EscalatedProblemsError) IterProblems() iter.Seq[Problem] {
	return slices.Values(err.problems)
}

// Manifest describes the entirety of data and behavior of a site.
// It wraps [*schema.Manifest].
type Manifest struct {
	proto *schema.Manifest
}

// NewManifest creates a new manifest that only contains the root directory.
func NewManifest() Manifest {
	return Manifest{
		&schema.Manifest{
			Contents: map[string]*schema.Entry{
				"": {Type: schema.Type_Directory.Enum()},
			},
		},
	}
}

// CopyManifest creates a deep copy of another manifest.
func CopyManifest(other Manifest) (result Manifest) {
	result = Manifest{&schema.Manifest{}}
	proto.Merge(result.Proto(), other.Proto())
	return result
}

// FIXME transitional
func ManifestFromProto(proto *schema.Manifest) Manifest {
	return Manifest{proto}
}

// IsValid determines whether the manifest is valid. Empty manifests are invalid.
func (m Manifest) IsValid() bool {
	return m.proto != nil
}

// MustValid ensures the manifest is valid by panicking if it is not.
func (m Manifest) MustValid() Manifest {
	if !m.IsValid() {
		panic(errors.New("invalid manifest"))
	}
	return m
}

// Proto returns underlying Protobuf object, used only for testing and data recovery.
func (m Manifest) Proto() *schema.Manifest {
	return m.MustValid().proto
}

// EqualManifest compares two manifests by value.
func EqualManifest(a Manifest, b Manifest) bool {
	return proto.Equal(a.Proto(), b.Proto())
}

// DecodeManifest creates a manifest from a binary Protobuf representation.
func DecodeManifest(data []byte) (manifest Manifest, err error) {
	manifest = Manifest{&schema.Manifest{}}
	err = proto.Unmarshal(data, manifest.Proto())
	return
}

// Encode converts manifest to a stable, deterministic binary Protobuf representation.
func (m Manifest) Encode() []byte {
	data, err := proto.MarshalOptions{
		Deterministic: true,
	}.Marshal(m.Proto())
	if err != nil {
		panic(fmt.Errorf("protobuf.Marshal: %w", err))
	}
	return data
}

// EncodeJSON converts manifest to a human-readable, unstable JSON representation.
func (m Manifest) EncodeJSON() []byte {
	json, err := protojson.MarshalOptions{
		Multiline:         true,
		EmitDefaultValues: true,
	}.Marshal(m.Proto())
	if err != nil {
		panic(fmt.Errorf("protobuf.Marshal: %w", err))
	}
	return json
}

// Source describes origin of the site contents.
func (m Manifest) Source() Source {
	proto := m.Proto()
	// The errors below are deliberately ignored; we do want to return empty values for invalid
	// source metadata.
	var repoURL *url.URL
	if stringURL := proto.GetRepoUrl(); stringURL != "" {
		repoURL, _ = url.Parse(stringURL)
	}
	branch := proto.GetBranch()
	commit, _ := GitObjectIDFromHex(proto.GetCommit())
	return Source{repoURL, branch, commit}
}

// SetSource updates the origin of the site contents.
func (m Manifest) SetSource(sourceInfo Source) {
	proto := m.Proto()
	if sourceInfo.RepoURL != nil {
		proto.RepoUrl = new(sourceInfo.RepoURL.String())
	} else {
		proto.RepoUrl = nil
	}
	if sourceInfo.Branch != "" {
		proto.Branch = new(sourceInfo.Branch)
	} else {
		proto.Branch = nil
	}
	if sourceInfo.Commit.IsValid() {
		proto.Commit = new(sourceInfo.Commit.String())
	} else {
		proto.Commit = nil
	}
}

// Comment returns a free-form comment.
func (m Manifest) Comment() string {
	return m.Proto().GetComment()
}

// SetComment updates the free-form comment.
func (m Manifest) SetComment(comment string) {
	m.Proto().Comment = new(comment)
}

// GetEntry retrieves an entry at given path, or an invalid entry if there isn't one.
func (m Manifest) GetEntry(path string) Entry {
	if entry, ok := m.Proto().Contents[path]; ok {
		return Entry{entry}
	}
	return Entry{}
}

// InsertEntry inserts entry at given path. Any existing entry at that path is replaced.
// Panics if path is absolute or contains . or .. path segments; path is not normalized.
func (m Manifest) InsertEntry(path string, entry Entry) error {
	if strings.HasPrefix(path, "/") {
		panic(errors.New("path cannot be absolute"))
	}
	for _, segment := range PathSegments(path) {
		if segment == "." || segment == ".." {
			panic(fmt.Errorf("invalid path segment %q", segment))
		}
	}
	m.Proto().Contents[path] = entry.Proto()
	return nil
}

// RemoveEntry removes entry at given path, if any.
func (m Manifest) RemoveEntry(path string) {
	delete(m.Proto().Contents, path)
}

// IterEntriesMode selects what [IterEntries] will yield.
type IterEntriesMode int

const (
	// Return only external entries (manifest contents). Use for HTTP GET responses, etc.
	IterEntries_External IterEntriesMode = iota
	// Return both external and internal entries (manifest contents and synthetic _headers
	// and _redirects files). Use for archive downloads.
	IterEntries_Internal
)

// IterEntries returns an iterator yielding entries with their paths.
func (m Manifest) IterEntries(mode IterEntriesMode) iter.Seq2[string, Entry] {
	proto := m.Proto()
	return func(yield func(string, Entry) bool) {
		for _, path := range slices.Sorted(maps.Keys(proto.Contents)) {
			if !yield(path, m.GetEntry(path)) {
				return
			}
		}
		if mode == IterEntries_Internal {
			// Synthesize _redirects
			if redirectRules := slices.Collect(m.IterRedirects()); len(redirectRules) > 0 {
				if !yield(RedirectsFileName, NewFileEntryExplicit(
					// Panics if a parameter is invalid, but we reject this during validation.
					[]byte(must(redirects.UnparseString(redirectRules))),
					ContentType("text/plain"),
					GitObjectFormat_Invalid,
				).Entry) {
					return
				}
			}
			// Synthesize _headers
			if headerRules := slices.Collect(m.IterHeaders()); len(headerRules) > 0 {
				if !yield(HeadersFileName, NewFileEntryExplicit(
					// Panics if a parameter is invalid, but we reject this during validation.
					[]byte(must(headers.UnparseString(headerRules))),
					ContentType("text/plain"),
					GitObjectFormat_Invalid,
				).Entry) {
					return
				}
			}
		}
	}
}

// ClearEntries removes all non-synthetic entries from the manifest.
func (m Manifest) ClearEntries() {
	m.Proto().Contents = map[string]*schema.Entry{}
}

// SetRedirects replaces the list of redirect rules. Status 200 rules are validated against
// [project] to ensure their 'to' URL is meaningful. Errors are appended as problems.
func (m Manifest) SetRedirects(project names.Project, rules []redirects.Rule) {
	proto := m.Proto()
	for index, rule := range rules {
		if err := validateRedirectRule(project, &rule); err != nil {
			ruleString := must(redirects.UnparseString([]redirects.Rule{rule}))
			m.AddRuleProblem(RedirectsFileName, index,
				"%q: %s", strings.TrimSpace(ruleString), err)
			continue
		}
		proto.Redirects = append(proto.Redirects, &schema.RedirectRule{
			From:   new(rule.From),
			To:     new(rule.To),
			Status: new(uint32(rule.Status)),
			Force:  new(rule.Force),
		})
	}
}

// IterRedirects returns an iterator yielding redirect rules.
func (m Manifest) IterRedirects() iter.Seq[redirects.Rule] {
	proto := m.Proto()
	return func(yield func(redirects.Rule) bool) {
		for _, rule := range proto.Redirects {
			if !yield(redirects.Rule{
				From:   rule.GetFrom(),
				To:     rule.GetTo(),
				Status: int(rule.GetStatus()),
				Force:  rule.GetForce(),
			}) {
				return
			}
		}
	}
}

// SetHeaders replaces the list of header rules. Errors are appended as problems.
func (m Manifest) SetHeaders(policy *HeadersPolicy, rules []headers.Rule) {
	proto := m.Proto()
	for index, rule := range rules {
		if err := validateHeaderRule(policy, &rule); err != nil {
			m.AddRuleProblem(HeadersFileName, index,
				"%q: %s", rule.Path, err)
			continue
		}
		headerMap := []*schema.Header{}
		credentials := []*schema.BasicCredential{}
		hasBasicAuth := false
		for header, values := range rule.Headers {
			switch header {
			case "Basic-Auth": // Handle pseudo-headers specially.
				hasBasicAuth = true
				for _, value := range values {
					for usernamePassword := range strings.SplitSeq(value, " ") {
						if usernamePassword == "" {
							continue
						}
						if username, password, found := strings.Cut(usernamePassword, ":"); !found {
							m.AddRuleProblem(HeadersFileName, index,
								"%q: malformed Basic-Auth credential", rule.Path)
							continue
						} else {
							credentials = append(credentials, &schema.BasicCredential{
								Username: new(username),
								Password: new(password),
							})
						}
					}
				}
			default: // Any other header is included verbatim.
				headerMap = append(headerMap, &schema.Header{
					Name:   new(header),
					Values: values,
				})
			}
		}
		// Note that we may add an empty `headerMap` here even if only credentials are defined.
		// This is intentional: in `_headers` files processing terminates at the first matching
		// clause, and Netlify mixes Basic-Auth with all the other headers.
		proto.Headers = append(proto.Headers, &schema.HeaderRule{
			Path:      new(rule.Path),
			HeaderMap: headerMap,
		})
		// We're using `hasBasicAuth` instead of `len(credentials) > 0` so that if a `_headers`
		// file defines only malformed credentials, we still add a rule (that in effect always
		// denies access).
		if hasBasicAuth {
			proto.BasicAuth = append(proto.BasicAuth, &schema.BasicAuthRule{
				Path:        new(rule.Path),
				Credentials: credentials,
			})
		}
	}
}

// IterHeaders returns an iterator yielding header rules.
func (m Manifest) IterHeaders() iter.Seq[headers.Rule] {
	proto := m.Proto()
	return func(yield func(headers.Rule) bool) {
		for _, rule := range proto.GetHeaders() {
			headerMap := http.Header{}
			for _, header := range rule.GetHeaderMap() {
				headerMap[header.GetName()] = header.GetValues()
			}
			if !yield(headers.Rule{
				Path:    rule.GetPath(),
				Headers: headerMap,
			}) {
				return
			}
		}
	}
}

// IterBasicAuth returns an iterator yielding basic authentication rules. These rules are defined
// using the Basic-Auth pseudo-header, recognized in [SetHeaders].
func (m Manifest) IterBasicAuth() iter.Seq[BasicAuthRule] {
	proto := m.Proto()
	return func(yield func(BasicAuthRule) bool) {
		for _, rule := range proto.GetBasicAuth() {
			credentials := []BasicCredential{}
			for _, credential := range rule.GetCredentials() {
				credentials = append(credentials, BasicCredential{
					Username: credential.GetUsername(),
					Password: credential.GetPassword(),
				})
			}
			if !yield(BasicAuthRule{
				Path:        rule.GetPath(),
				Credentials: credentials,
			}) {
				return
			}
		}
	}
}

// HasBasicAuth returns whether manifest has any basic authentication rules. Such a manifest should
// be protected against unintended disclosure of its serialized form.
func (m Manifest) HasBasicAuth() bool {
	return len(m.Proto().GetBasicAuth()) > 0
}

// AddFileProblem appends a problem relating to a file at the given path.
func (m Manifest) AddFileProblem(path string, format string, args ...any) error {
	return m.AddProblem(Problem{"/" + path, fmt.Sprintf(format, args...)})
}

// AddRuleProblem appends a problem relating to a rule in a special file. Index is specified
// zero-based (as in the array) and rendered one-based (human-readable).
func (m Manifest) AddRuleProblem(file string, index int, format string, args ...any) error {
	return m.AddProblem(Problem{fmt.Sprintf("%s#%d", file, index+1), fmt.Sprintf(format, args...)})
}

// AddProblem appends a problem to the list of problems and returns an error formatted
// like [Problem.String].
func (m Manifest) AddProblem(problem Problem) error {
	proto := m.Proto()
	proto.Problems = append(proto.Problems, &schema.Problem{
		Context: new(problem.Context),
		Cause:   new(problem.Cause),
	})
	return problem
}

// ProblemScope denotes a subset of problems to consider.
type ProblemScope int

const (
	ProblemScope_All ProblemScope = iota
	ProblemScope_None
)

// IterProblems performs IterProblemsScope(ProblemScope_All).
func (m Manifest) IterProblems() iter.Seq[Problem] {
	return m.IterProblemsScope(ProblemScope_All)
}

// IterProblemsScope returns an iterator yielding context and cause of each problem
// with the given scope.
func (m Manifest) IterProblemsScope(scope ProblemScope) iter.Seq[Problem] {
	proto := m.Proto()
	return func(yield func(Problem) bool) {
		if scope == ProblemScope_None {
			return
		}
		for _, problem := range proto.Problems {
			if !yield(Problem{problem.GetContext(), problem.GetCause()}) {
				return
			}
		}
	}
}

// HasProblems returns whether the manifest has any problems.
func (m Manifest) HasProblems(scope ProblemScope) bool {
	for range m.IterProblemsScope(scope) {
		return true
	}
	return false
}

// EscalateProblems returns [EscalatedProblemsError] if there are any problems, nil otherwise.
// This may be used to implement a "-Werror" like facility.
func (m Manifest) EscalateProblems(scope ProblemScope) error {
	problems := slices.Collect(m.IterProblemsScope(scope))
	if len(problems) > 0 {
		return EscalatedProblemsError{problems}
	}
	return nil
}

// ExpiresAt returns expiration time, or nil if the manifest does not expire. Whenever not nil,
// the time will never be zero (m.ExpiresAt().IsZero() is never true).
func (m Manifest) ExpiresAt() (expiresAt *time.Time) {
	proto := m.Proto()
	if proto.ExpiresAt != nil {
		time := proto.ExpiresAt.AsTime()
		if time.IsZero() {
			panic(errors.New("invalid expiration time"))
		}
		expiresAt = &time
	}
	return
}

// SetExpiresAt updates expiration time. Panics if the time is not nil and zero.
func (m Manifest) SetExpiresAt(expiresAt *time.Time) {
	proto := m.Proto()
	if expiresAt == nil {
		proto.ExpiresAt = nil
	} else if expiresAt.IsZero() {
		panic(errors.New("invalid expiration time"))
	} else {
		proto.ExpiresAt = timestamppb.New(*expiresAt)
	}
}

// Corrupted returns whether the manifest cannot be used anymore due to data corruption.
func (m Manifest) Corrupted() bool {
	return m.Proto().GetCorrupted()
}

// SetCorrupted marks the manifest as corrupted. There is no way to reverse this.
func (m Manifest) SetCorrupted() {
	m.Proto().Corrupted = new(true)
}

// IsEmpty checks whether the manifest contains any real or synthetic entries. The root directory
// does not count.
func (m Manifest) IsEmpty() bool {
	for path, entry := range m.IterEntries(IterEntries_Internal) {
		if !(path == "" && entry.Mode() == Mode_Dir) {
			return false
		}
	}
	return true
}

// IndexByGitHash returns a map from Git hash to entry.
func (m Manifest) IndexByGitHash() (index map[GitObjectID]Entry) {
	index = map[GitObjectID]Entry{}
	for _, entry := range m.IterEntries(IterEntries_External) {
		if file := entry.AsFile(); file != nil {
			if hash := file.GitHash(); hash.IsValid() {
				index[hash] = entry
			}
		}
	}
	return index
}

func (m Manifest) collectStatistics(ctx context.Context) {
	proto := m.Proto()

	// FIXME observe compression?
	// span, _ := ObserveFunction(ctx, "CompressFiles")
	// defer span.Finish()

	var originalSize datasize.ByteSize
	var encodedSize datasize.ByteSize
	var storedSize datasize.ByteSize
	blobsSeen := map[string]unit{}
	for _, entry := range m.IterEntries(IterEntries_External) {
		if file := entry.AsFile(); file != nil {
			originalSize += file.Size()
			encodedSize += file.EncodedSize()
			if file.proto.GetType() == schema.Type_ExternalFile {
				blobRef := string(file.proto.GetData())
				if _, ok := blobsSeen[blobRef]; !ok {
					blobsSeen[blobRef] = unit{}
					storedSize += file.EncodedSize()
				}
			}
		}
	}
	proto.OriginalSize = new(uint64(originalSize))
	proto.EncodedSize = new(uint64(encodedSize))
	proto.StoredSize = new(uint64(storedSize))

	if originalSize != 0 {
		spaceSaving := (float64(originalSize) - float64(encodedSize)) / float64(originalSize)
		logc.Printf(ctx, "compress: %s original, %s encoded (saved %.2f%%)",
			originalSize.HR(),
			encodedSize.HR(),
			spaceSaving*100.0,
		)
		// FIXME
		// siteCompressionSpaceSaving.
		// 	Observe(spaceSaving)
	}
}

func (m Manifest) Statistics() Statistics {
	proto := m.Proto()
	return Statistics{
		OriginalSize: datasize.ByteSize(proto.GetOriginalSize()),
		EncodedSize:  datasize.ByteSize(proto.GetEncodedSize()),
		StoredSize:   datasize.ByteSize(proto.GetStoredSize()),
	}
}

// getEntryData retrieves the data of a special file entry (like _redirects) at the given path,
// if one exists and is a file entry. Panics if the special file entry is stored externally;
// this should never happen.
func (m Manifest) getEntryData(path string) (data []byte, err error) {
	if entry := m.GetEntry(path); !entry.IsValid() {
		return nil, nil
	} else if file := entry.AsFile(); file == nil {
		m.AddFileProblem(path, "not a regular file")
		return nil, nil
	} else {
		reader, err := file.Read(context.Background(), NopBlobStorage{}, Encoding_Identity)
		if err != nil {
			panic(errors.New("unexpected external file"))
		}
		data, err := io.ReadAll(reader)
		reader.Close()
		return data, err
	}
}

// Finish completes an in-progress manifest. Call this function once per [NewManifest] call,
// before the manifest is written to storage.
func (m Manifest) Finish(
	ctx context.Context, project names.Project, headersPolicy *HeadersPolicy,
) error {
	// Parse _redirects.
	if data, err := m.getEntryData(RedirectsFileName); err != nil {
		return err
	} else if data != nil {
		if rules, err := redirects.ParseString(string(data)); err != nil {
			m.AddFileProblem(RedirectsFileName, "syntax error: %s", err)
		} else {
			m.RemoveEntry(RedirectsFileName)
			m.SetRedirects(project, rules)
		}
	}

	// Parse _headers.
	if data, err := m.getEntryData(HeadersFileName); err != nil {
		return err
	} else if data != nil {
		if rules, err := headers.ParseString(string(data)); err != nil {
			m.AddFileProblem(HeadersFileName, "syntax error: %s", err)
		} else {
			m.RemoveEntry(HeadersFileName)
			m.SetHeaders(headersPolicy, rules)
		}
	}

	// Lint redirect rules (regardless of source).
	m.lintRedirects(project)

	// Calculate statistics, now that special files have been removed.
	m.collectStatistics(ctx)

	return nil
}
