package git_pages

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"codeberg.org/git-pages/git-pages/src/logc"
	"codeberg.org/git-pages/git-pages/src/names"
	"github.com/klauspost/compress/zstd"
	"github.com/pquerna/cachecontrol/cacheobject"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const notFoundPage = "404.html"

var (
	serveEncodingCount = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "git_pages_serve_encoding_count",
		Help: "Count of blob transform vs negotiated encoding",
	}, []string{"transform", "negotiated"})

	siteUpdatesCount = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "git_pages_site_updates",
		Help: "Count of site updates in total",
	}, []string{"via"})
	siteUpdateOkCount = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "git_pages_site_update_ok",
		Help: "Count of successful site updates",
	}, []string{"outcome"})
	siteUpdateErrorCount = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "git_pages_site_update_error",
		Help: "Count of failed site updates",
	}, []string{"cause"})
)

func observeSiteUpdate(via string, result *UpdateResult) {
	siteUpdatesCount.With(prometheus.Labels{"via": via}).Inc()
	switch result.outcome {
	case UpdateError:
		siteUpdateErrorCount.With(prometheus.Labels{"cause": "other"}).Inc()
	case UpdateTimeout:
		siteUpdateErrorCount.With(prometheus.Labels{"cause": "timeout"}).Inc()
	case UpdateNoChange:
		siteUpdateOkCount.With(prometheus.Labels{"outcome": "no-change"}).Inc()
	case UpdateCreated:
		siteUpdateOkCount.With(prometheus.Labels{"outcome": "created"}).Inc()
	case UpdateReplaced:
		siteUpdateOkCount.With(prometheus.Labels{"outcome": "replaced"}).Inc()
	case UpdateDeleted:
		siteUpdateOkCount.With(prometheus.Labels{"outcome": "deleted"}).Inc()
	}
}

func copyForgeAuthToPrincipal(principal *Principal, auth *Authorization) {
	if auth.forgeUser != nil {
		principal.ForgeUser = auth.forgeUser
	}

	repoURL := auth.ForgeRepoURL()
	if repoURL != "" {
		principal.RepoUrl = &repoURL
	}
}

func GetDomain(r *http.Request) (domain names.Domain, err error) {
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}

	mode := names.ParseDomainStrict
	if config.Feature("relaxed-idna") {
		mode = names.ParseDomainRelaxed
	}

	return names.ParseDomain(host, mode)
}

func GetSite(r *http.Request) (site names.Site, err error) {
	domain, err := GetDomain(r)
	if err != nil {
		return
	}

	project, err := names.ParseProjectURL(r.URL)
	if err != nil {
		return
	}

	site = names.Site{Domain: domain, Project: project}
	return
}

func writeRedirect(w http.ResponseWriter, code int, path string) {
	w.Header().Set("Location", path)
	w.WriteHeader(code)
	fmt.Fprintf(w, "see %s\n", path)
}

// The `clauspost/compress/zstd` package recommends reusing a decompressor to avoid repeated
// allocations of internal buffers.
var zstdDecoder, _ = zstd.NewReader(nil)

func getPage(w http.ResponseWriter, r *http.Request) error {
	var err error
	var sitePath string
	var manifest *Manifest
	var metadata ManifestMetadata

	if config.Feature("acme") {
		if r.TLS == nil && config.Server.Https != "-" {
			// If the pages server is not listening on port 443, it is presumed that traffic will
			// be proxied to the configured listener from tcp/:443 by some other application.
			u := *r.URL
			u.Scheme = "https"
			u.Host = r.Host
			w.Header().Add("Strict-Transport-Security", "max-age=31536000")
			http.Redirect(w, r, u.String(), http.StatusPermanentRedirect)
			return nil
		}
	}

	cacheControl, err := cacheobject.ParseRequestCacheControl(r.Header.Get("Cache-Control"))
	if err != nil {
		cacheControl = &cacheobject.RequestCacheDirectives{
			MaxAge:   -1,
			MaxStale: -1,
			MinFresh: -1,
		}
	}

	bypassCache := cacheControl.NoCache || cacheControl.MaxAge == 0

	domain, err := GetDomain(r)
	if err != nil {
		return err
	}

	type indexManifestResult struct {
		manifest *Manifest
		metadata ManifestMetadata
		err      error
	}
	indexManifestCh := make(chan indexManifestResult, 1)
	go func() {
		site := names.Site{Domain: domain, Project: names.IndexProject}
		if existenceCache.CheckSite(r.Context(), site).IsImpossible() {
			close(indexManifestCh)
			return
		}
		manifest, metadata, err := backend.GetManifest(
			r.Context(), site, GetManifestOptions{BypassCache: bypassCache},
		)
		indexManifestCh <- (indexManifestResult{manifest, metadata, err})
	}()

	err = nil
	sitePath = strings.TrimPrefix(r.URL.Path, "/")
	projectPathPrefix := "/" // 2xx and 4xx redirect target URLs must start with this prefix
	if projectName, projectPath, hasProjectSlash := strings.Cut(sitePath, "/"); projectName != "" {
		var project names.Project
		var projectNameErr error
		if project, projectNameErr = names.ParseProject(projectName); projectNameErr == nil {
			site := names.Site{Domain: domain, Project: project}
			if existenceCache.CheckSite(r.Context(), site).IsPossible() {
				var projectManifest *Manifest
				var projectMetadata ManifestMetadata
				projectManifest, projectMetadata, err = backend.GetManifest(
					r.Context(), site, GetManifestOptions{BypassCache: bypassCache},
				)
				if err == nil {
					if !hasProjectSlash {
						newURL := *r.URL
						newURL.Path += "/"
						writeRedirect(w, http.StatusFound, newURL.String())
						return nil
					}
					sitePath, manifest, metadata = projectPath, projectManifest, projectMetadata
					projectPathPrefix = fmt.Sprintf("/%s/", projectName)
				}
			}
		}
	}
	if manifest == nil && (err == nil || errors.Is(err, ErrObjectNotFound)) {
		result := <-indexManifestCh
		manifest, metadata, err = result.manifest, result.metadata, result.err
		if manifest == nil && (err == nil || errors.Is(err, ErrObjectNotFound)) {
			if fallback != nil {
				logc.Printf(r.Context(), "fallback: %s via %s", domain, config.Fallback.ProxyTo)
				fallback.ServeHTTP(w, r)
				return nil
			} else {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprintf(w, "site not found\n")
				return err
			}
		}
	}
	if err != nil {
		ObserveError(err) // all storage errors must be reported
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, "internal server error (%s)\n", err)
		return err
	}

	if r.Header.Get("Origin") != "" {
		// allow JavaScript code to access responses (including errors) even across origins
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}

	if sitePath == ".git-pages" {
		// metadata directory name shouldn't be served even if present in site manifest
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, "not found\n")
		return nil
	}
	if metadataPath, found := strings.CutPrefix(sitePath, ".git-pages/"); found {
		lastModified := metadata.LastModified.UTC().Format(http.TimeFormat)
		switch {
		case metadataPath == "health":
			w.Header().Add("Last-Modified", lastModified)
			w.Header().Add("ETag", fmt.Sprintf("\"%s\"", metadata.ETag))
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, "ok\n")
			return nil

		case metadataPath == "manifest.json" || metadataPath == "manifest.pb":
			// metadata requests require authorization to avoid making pushes from private
			// repositories enumerable or exposing basic-auth protected sections
			_, err := AuthorizeMetadataRetrieval(r, ManifestHasBasicAuth(manifest))
			if err != nil {
				return err
			}

			var contentType string
			var content []byte
			switch metadataPath {
			case "manifest.json":
				contentType = "application/protobuf+json; charset=utf-8"
				content = ManifestJSON(manifest)
			case "manifest.pb":
				contentType = "application/protobuf"
				content = EncodeManifest(manifest)
			}

			w.Header().Add("Content-Type", contentType)
			w.Header().Add("Last-Modified", lastModified)
			w.Header().Add("ETag", fmt.Sprintf("\"%s-manifest\"", metadata.ETag))
			w.WriteHeader(http.StatusOK)
			w.Write(content)
			return nil

		case metadataPath == "archive.tar":
			// same as above
			_, err := AuthorizeMetadataRetrieval(r, ManifestHasBasicAuth(manifest))
			if err != nil {
				return err
			}

			// we only offer `/.git-pages/archive.tar` and not the `.tar.gz`/`.tar.zst` variants
			// because HTTP can already request compression using the `Content-Encoding` mechanism
			acceptedEncodings := ParseAcceptEncodingHeader(r.Header.Get("Accept-Encoding"))
			w.Header().Add("Vary", "Accept-Encoding")
			negotiated := acceptedEncodings.Negotiate("zstd", "gzip", "identity")
			if negotiated != "" {
				w.Header().Set("Content-Encoding", negotiated)
			}
			w.Header().Add("Content-Type", "application/x-tar")
			w.Header().Add("Last-Modified", lastModified)
			w.Header().Add("ETag", fmt.Sprintf("\"%s-archive\"", metadata.ETag))
			w.Header().Add("Transfer-Encoding", "chunked")
			w.WriteHeader(http.StatusOK)
			var iow io.Writer
			switch negotiated {
			case "", "identity":
				iow = w
			case "gzip":
				iow = gzip.NewWriter(w)
			case "zstd":
				iow, _ = zstd.NewWriter(w)
			}
			err = CollectTar(r.Context(), iow, manifest, metadata)
			if closer, ok := iow.(io.Closer); ok {
				closer.Close() // only for gzip and zstd
			}
			return err

		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprintf(w, "not found\n")
			return nil
		}
	}

	// Apply basic-auth rules before checking existence of a path to avoid leaking the latter.
	authorized, err := ApplyBasicAuthRules(manifest, &url.URL{Path: sitePath}, r)
	if err != nil {
		// See comment below for the error case under `ApplyHeaderRules`.
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, "%s\n", err)
		return err
	} else if !authorized {
		w.Header().Set("WWW-Authenticate", `Basic charset="UTF-8"`)
		w.WriteHeader(http.StatusUnauthorized)
		return nil
	}

	entryPath := sitePath
	entry := (*Entry)(nil)
	appliedRedirect := false
	status := http.StatusOK
	reader := io.ReadSeeker(nil)
	mtime := time.Time{}
	for {
		endsInSlash := false
		entryPath, endsInSlash = strings.CutSuffix(entryPath, "/")
		entryPath, err = ExpandSymlinks(manifest, entryPath)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprintln(w, err)
			return err
		}
		entry = manifest.Contents[entryPath]
		if entry != nil && IsEntryRegularFile(entry) && endsInSlash {
			entry = nil
		}
		if !appliedRedirect {
			redirectKind := RedirectAny
			if entry != nil && entry.GetType() != Type_InvalidEntry {
				redirectKind = RedirectForce
			}
			originalURL := (&url.URL{Host: r.Host}).ResolveReference(r.URL)
			_, redirectURL, redirectStatus := ApplyRedirectRules(manifest, originalURL, redirectKind)
			if Is3xxHTTPStatus(redirectStatus) {
				writeRedirect(w, redirectStatus, redirectURL.String())
				return nil
			} else if redirectURL != nil {
				// Target URLs have an absolute path, but we need a relative path to search for
				// an entry.
				var redirectOk bool
				entryPath, redirectOk = strings.CutPrefix(redirectURL.Path, projectPathPrefix)
				if !redirectOk {
					w.WriteHeader(http.StatusNotFound)
					err := fmt.Errorf("invalid redirect")
					fmt.Fprintf(w, "%s", err)
					return err
				}
				status = int(redirectStatus)
				// Apply user redirects at most once; if something ends in a loop, it should be
				// the user agent, not the pages server.
				appliedRedirect = true
				continue
			}
		}
		if entry == nil || entry.GetType() == Type_InvalidEntry {
			status = http.StatusNotFound
			if entryPath != notFoundPage {
				entryPath = notFoundPage
				continue
			} else {
				reader = bytes.NewReader([]byte("not found\n"))
				break
			}
		} else if entry.GetType() == Type_InlineFile {
			reader = bytes.NewReader(entry.Data)
		} else if entry.GetType() == Type_ExternalFile {
			etag := fmt.Sprintf(`"%s"`, entry.Data)
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return nil
			} else {
				var blobName names.Blob
				var blobMetadata BlobMetadata
				if blobName, err = names.ParseBlob(string(entry.Data)); err == nil {
					reader, blobMetadata, err = backend.GetBlob(r.Context(), blobName)
				}
				if err != nil {
					ObserveError(err) // all storage errors must be reported
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprintf(w, "internal server error: %s\n", err)
					return err
				}
				mtime = blobMetadata.LastModified
				w.Header().Set("ETag", etag)
			}
		} else if entry.GetType() == Type_Directory {
			if strings.HasSuffix(r.URL.Path, "/") {
				entryPath = path.Join(entryPath, "index.html")
				continue
			} else {
				// redirect from `dir` to `dir/`, otherwise when `dir/index.html` is served,
				// links in it will have the wrong base URL
				newURL := *r.URL
				newURL.Path += "/"
				writeRedirect(w, http.StatusFound, newURL.String())
				return nil
			}
		} else if entry.GetType() == Type_Symlink {
			return fmt.Errorf("unexpected symlink")
		}
		break
	}
	if closer, ok := reader.(io.Closer); ok {
		defer closer.Close()
	}

	var offeredEncodings []string
	acceptedEncodings := ParseAcceptEncodingHeader(r.Header.Get("Accept-Encoding"))
	w.Header().Add("Vary", "Accept-Encoding")
	negotiatedEncoding := true
	switch entry.GetTransform() {
	case Transform_Identity:
		offeredEncodings = []string{"identity"}
		switch acceptedEncodings.Negotiate(offeredEncodings...) {
		case "identity":
			serveEncodingCount.
				With(prometheus.Labels{"transform": "identity", "negotiated": "identity"}).
				Inc()
		default:
			negotiatedEncoding = false
			serveEncodingCount.
				With(prometheus.Labels{"transform": "identity", "negotiated": "failure"}).
				Inc()
		}
	case Transform_Zstd:
		offeredEncodings = []string{"zstd", "identity"}
		if entry.ContentType == nil {
			// If Content-Type is unset, `http.ServeContent` will try to sniff
			// the file contents. That won't work if it's compressed.
			offeredEncodings = []string{"identity"}
		}
		switch acceptedEncodings.Negotiate(offeredEncodings...) {
		case "zstd":
			// Set Content-Length ourselves since `http.ServeContent` only sets
			// it if Content-Encoding is unset or if it's a range request.
			w.Header().Set("Content-Length", strconv.FormatUint(entry.GetTransformedSize(), 10))
			w.Header().Set("Content-Encoding", "zstd")
			serveEncodingCount.
				With(prometheus.Labels{"transform": "zstd", "negotiated": "zstd"}).
				Inc()
		case "identity":
			compressedData, _ := io.ReadAll(reader)
			decompressedData, err := zstdDecoder.DecodeAll(compressedData, []byte{})
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprintf(w, "internal server error: %s\n", err)
				return err
			}
			reader = bytes.NewReader(decompressedData)
			serveEncodingCount.
				With(prometheus.Labels{"transform": "zstd", "negotiated": "identity"}).
				Inc()
		default:
			negotiatedEncoding = false
			serveEncodingCount.
				With(prometheus.Labels{"transform": "zstd", "negotiated": "failure"}).
				Inc()
		}
	default:
		return fmt.Errorf("unexpected transform")
	}
	if !negotiatedEncoding {
		w.Header().Set("Accept-Encoding", strings.Join(offeredEncodings, ", "))
		w.WriteHeader(http.StatusNotAcceptable)
		err := fmt.Errorf("no supported content encodings (Accept-Encoding: %s)",
			r.Header.Get("Accept-Encoding"))
		fmt.Fprintf(w, "%s", err)
		return err
	}

	if entry != nil && entry.ContentType != nil {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Type", *entry.ContentType)
	}

	headersMatchURL := (&url.URL{Host: r.Host}).ResolveReference(r.URL)
	customHeaders, err := ApplyHeaderRules(manifest, headersMatchURL)
	if err != nil {
		// This is an "internal server error" from an HTTP point of view, but also
		// either an issue with the site or a misconfiguration from our point of view.
		// Since it's not a problem with the server we don't observe the error.
		//
		// Note that this behavior is different from a site upload with a malformed
		// `_headers` file (where it is semantically ignored); this is because a broken
		// upload is something the uploader can notice and fix, but a change in server
		// configuration is something they are unaware of and won't be notified of.
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintf(w, "%s\n", err)
		return err
	} else {
		// If the header has passed all of our stringent, deny-by-default checks, it means
		// it's good enough to overwrite whatever was our builtin option (if any).
		maps.Copy(w.Header(), customHeaders)
	}

	// decide on the HTTP status
	if status != 200 {
		w.WriteHeader(status)
		if reader != nil {
			io.Copy(w, reader)
		}
	} else {
		if _, hasCacheControl := w.Header()["Cache-Control"]; !hasCacheControl {
			// consider content fresh for 60 seconds (the same as the freshness interval of
			// manifests in the S3 backend), and use stale content anyway as long as it's not
			// older than a hour; while it is cheap to handle If-Modified-Since queries
			// server-side, on the client `max-age=0, must-revalidate` causes every resource
			// to block the page load every time
			w.Header().Set("Cache-Control", "max-age=60, stale-while-revalidate=3600")
			// see https://web.dev/articles/stale-while-revalidate for details
		}

		// http.ServeContent handles conditional requests and range requests
		http.ServeContent(w, r, entryPath, mtime, reader)
	}
	return nil
}

func checkDryRun(w http.ResponseWriter, r *http.Request) bool {
	// "Dry run" requests are used to non-destructively check if the request would have
	// successfully been authorized.
	if r.Header.Get("Dry-Run") != "" {
		fmt.Fprintln(w, "dry-run ok")
		return true
	}
	return false
}

func getUpdateOptions(
	w http.ResponseWriter, r *http.Request, auth *Authorization,
) (opts UpdateOptions, ok bool) {
	var err error

	if expires := r.Header.Get("Expires"); expires != "" {
		opts.expiresAt, err = time.Parse(http.TimeFormat, expires)
		if err != nil {
			http.Error(w, "malformed Expires: header", http.StatusBadRequest)
			return
		}
		if !config.Limits.AllowExpiration {
			http.Error(w, "expiration forbidden by policy", http.StatusBadRequest)
			return
		}
	}
	if !auth.expiresNoLater.IsZero() {
		if opts.expiresAt.IsZero() || opts.expiresAt.After(auth.expiresNoLater) {
			opts.expiresAt = auth.expiresNoLater
		}
	}

	switch r.Header.Get("If-Problems") {
	case "", "*":
		opts.problems = ProblemsNonFatal
	case "none":
		opts.problems = ProblemsFatal
	default:
		http.Error(w, "malformed If-Problems: header", http.StatusBadRequest)
		return
	}

	ok = true
	return
}

func putPage(w http.ResponseWriter, r *http.Request) error {
	var result UpdateResult

	for _, header := range []string{
		"If-Modified-Since", "If-Unmodified-Since", "If-Match", "If-None-Match",
	} {
		if r.Header.Get(header) != "" {
			http.Error(w, fmt.Sprintf("unsupported precondition %s", header), http.StatusBadRequest)
			return nil
		}
	}

	site, err := GetSite(r)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(config.Limits.UpdateTimeout))
	defer cancel()

	contentType := getMediaType(r.Header.Get("Content-Type"))
	switch contentType {
	case "application/x-www-form-urlencoded":
		auth, err := AuthorizeUpdateFromRepository(r)
		if err != nil {
			return err
		}

		// URLs have no length limit, but 64K seems enough for a repository URL
		requestBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 65536))
		if err != nil {
			return fmt.Errorf("body read: %w", err)
		}

		repoURL := string(requestBody)
		if err := AuthorizeRepository(repoURL, auth); err != nil {
			return err
		}

		branch := "pages"
		if customBranch := r.Header.Get("Branch"); customBranch != "" {
			branch = customBranch
		}
		if err := AuthorizeBranch(branch, auth); err != nil {
			return err
		}

		opts, ok := getUpdateOptions(w, r, auth)
		if !ok {
			return nil
		}

		if checkDryRun(w, r) {
			return nil
		}

		result = UpdateFromRepository(ctx, site, repoURL, branch, opts)

	default:
		auth, err := AuthorizeUpdateFromArchive(r)
		if err != nil {
			return err
		}

		principal := GetPrincipal(r.Context())
		copyForgeAuthToPrincipal(principal, auth)

		repoURL := auth.ForgeRepoURL()

		opts, ok := getUpdateOptions(w, r, auth)
		if !ok {
			return nil
		}

		if checkDryRun(w, r) {
			return nil
		}

		// request body contains archive
		reader := http.MaxBytesReader(w, r.Body, int64(config.Limits.MaxSiteSize.Bytes()))
		result = UpdateFromArchive(ctx, site, repoURL, contentType, reader, opts)
	}

	return reportUpdateResult(w, r, result)
}

func patchPage(w http.ResponseWriter, r *http.Request) error {
	for _, header := range []string{
		"If-Modified-Since", "If-Unmodified-Since", "If-Match", "If-None-Match",
	} {
		if r.Header.Get(header) != "" {
			http.Error(w, fmt.Sprintf("unsupported precondition %s", header), http.StatusBadRequest)
			return nil
		}
	}

	site, err := GetSite(r)
	if err != nil {
		return err
	}

	auth, err := AuthorizeUpdateFromArchive(r)
	if err != nil {
		return err
	}

	principal := GetPrincipal(r.Context())
	copyForgeAuthToPrincipal(principal, auth)

	opts, ok := getUpdateOptions(w, r, auth)
	if !ok {
		return nil
	}

	if checkDryRun(w, r) {
		return nil
	}

	// Providing atomic compare-and-swap operations might be difficult or impossible depending
	// on the backend in use and its configuration, but for applications where a mostly-atomic
	// compare-and-swap operation is good enough (e.g. generating page previews) we don't want
	// to prevent the use of partial updates.
	wantAtomicCAS := r.Header.Get("Atomic")
	hasAtomicCAS := backend.HasAtomicCAS(r.Context())
	switch {
	case wantAtomicCAS == "yes" && hasAtomicCAS || wantAtomicCAS == "no":
		// all good
	case wantAtomicCAS == "yes":
		http.Error(w, "atomic partial updates unsupported", http.StatusPreconditionFailed)
		return nil
	case wantAtomicCAS == "":
		http.Error(w, "must provide \"Atomic: yes|no\" header", http.StatusPreconditionRequired)
		return nil
	default:
		http.Error(w, "malformed Atomic: header", http.StatusBadRequest)
		return nil
	}

	var parents CreateParentsMode
	switch r.Header.Get("Create-Parents") {
	case "", "no":
		parents = RequireParents
	case "yes":
		parents = CreateParents
	default:
		http.Error(w, "malformed Create-Parents: header", http.StatusBadRequest)
		return nil
	}

	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(config.Limits.UpdateTimeout))
	defer cancel()

	contentType := getMediaType(r.Header.Get("Content-Type"))
	reader := http.MaxBytesReader(w, r.Body, int64(config.Limits.MaxSiteSize.Bytes()))
	result := PartialUpdateFromArchive(ctx, site, contentType, reader, parents, opts)
	return reportUpdateResult(w, r, result)
}

func reportUpdateResult(w http.ResponseWriter, r *http.Request, result UpdateResult) error {
	var unresolvedRefErr UnresolvedRefError
	if result.outcome == UpdateError && errors.As(result.err, &unresolvedRefErr) {
		offeredContentTypes := []string{"text/plain", "application/vnd.git-pages.unresolved"}
		acceptedContentTypes := ParseAcceptHeader(r.Header.Get("Accept"))
		switch acceptedContentTypes.Negotiate(offeredContentTypes...) {
		default:
			w.Header().Set("Accept", strings.Join(offeredContentTypes, ", "))
			w.WriteHeader(http.StatusNotAcceptable)
			return fmt.Errorf("no supported content types (Accept: %s)", r.Header.Get("Accept"))
		case "application/vnd.git-pages.unresolved":
			w.Header().Set("Content-Type", "application/vnd.git-pages.unresolved")
			w.WriteHeader(http.StatusUnprocessableEntity)
			for _, missingRef := range unresolvedRefErr.missing {
				fmt.Fprintln(w, missingRef)
			}
			return nil
		case "text/plain":
			// handled below
		}
	}

	var fatalProblemsErr EscalatedProblemsError
	switch result.outcome {
	case UpdateError:
		if errors.Is(result.err, ErrSiteTooLarge) {
			w.WriteHeader(http.StatusUnprocessableEntity)
		} else if errors.Is(result.err, ErrManifestTooLarge) {
			w.WriteHeader(http.StatusUnprocessableEntity)
		} else if errors.Is(result.err, errArchiveFormat) {
			w.WriteHeader(http.StatusUnsupportedMediaType)
		} else if errors.Is(result.err, ErrArchiveTooLarge) {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		} else if IsArchiveParseError(result.err) {
			w.WriteHeader(http.StatusUnprocessableEntity)
		} else if errors.Is(result.err, ErrRepositoryTooLarge) {
			w.WriteHeader(http.StatusUnprocessableEntity)
		} else if errors.Is(result.err, ErrMalformedPatch) {
			w.WriteHeader(http.StatusUnprocessableEntity)
		} else if errors.Is(result.err, ErrPreconditionFailed) {
			w.WriteHeader(http.StatusPreconditionFailed)
		} else if errors.Is(result.err, ErrWriteConflict) {
			w.WriteHeader(http.StatusConflict)
		} else if errors.Is(result.err, ErrDomainFrozen) {
			w.WriteHeader(http.StatusForbidden)
		} else if errors.As(result.err, &unresolvedRefErr) {
			w.WriteHeader(http.StatusUnprocessableEntity)
		} else if errors.As(result.err, &fatalProblemsErr) {
			w.WriteHeader(http.StatusPreconditionFailed)
		} else {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	case UpdateTimeout:
		w.WriteHeader(http.StatusGatewayTimeout)
	case UpdateNoChange:
		w.Header().Add("Update-Result", "no-change")
	case UpdateCreated:
		w.Header().Add("Update-Result", "created")
	case UpdateReplaced:
		w.Header().Add("Update-Result", "replaced")
	case UpdateDeleted:
		w.Header().Add("Update-Result", "deleted")
	}
	if result.manifest != nil {
		if result.manifest.Commit != nil {
			fmt.Fprintln(w, *result.manifest.Commit)
		} else {
			fmt.Fprintln(w, "(archive)")
		}
		for _, problem := range GetProblemReport(result.manifest.Problems) {
			fmt.Fprintln(w, problem)
		}
	} else if result.err != nil {
		fmt.Fprintln(w, result.err)
		for _, problem := range GetProblemReport(fatalProblemsErr.problems) {
			fmt.Fprintln(w, problem)
		}
	} else {
		fmt.Fprintln(w, "internal error")
	}
	observeSiteUpdate("rest", &result)
	return nil
}

func deletePage(w http.ResponseWriter, r *http.Request) error {
	site, err := GetSite(r)
	if err != nil {
		return err
	}

	auth, err := AuthorizeDeletion(r)
	if err != nil {
		return err
	}

	principal := GetPrincipal(r.Context())
	copyForgeAuthToPrincipal(principal, auth)

	if checkDryRun(w, r) {
		return nil
	}

	if err = backend.DeleteManifest(r.Context(), site, ModifyManifestOptions{}); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintln(w, err)
	} else {
		w.Header().Add("Update-Result", "deleted")
		w.WriteHeader(http.StatusOK)
	}
	return err
}

func postPage(w http.ResponseWriter, r *http.Request) error {
	// The HTTP requests for webhook delivery usually have a short timeout. We start the timer
	// before doing any time-consuming work so that it's closely aligned to the client's timeout and
	// we can respond before the webhook delivery is considered failed.
	requestTimeout := 3 * time.Second
	requestTimer := time.NewTimer(requestTimeout)

	site, err := GetSite(r)
	if err != nil {
		return err
	}

	auth, err := AuthorizeUpdateFromRepository(r)
	if err != nil {
		return err
	}

	eventName := ""
	for _, header := range []string{
		"X-Forgejo-Event",
		"X-GitHub-Event",
		"X-Gitea-Event",
		"X-Gogs-Event",
	} {
		eventName = r.Header.Get(header)
		if eventName != "" {
			break
		}
	}

	if eventName == "" {
		http.Error(w,
			"expected a Forgejo, GitHub, Gitea, or Gogs webhook request", http.StatusBadRequest)
		return fmt.Errorf("event expected")
	}

	if eventName != "push" {
		http.Error(w, "only push events are allowed", http.StatusBadRequest)
		return fmt.Errorf("invalid event")
	}

	if r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "only JSON payload is allowed", http.StatusBadRequest)
		return fmt.Errorf("invalid content type")
	}

	// Event payloads have no length limit, but events bigger than 16M seem excessive.
	requestBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16*1048576))
	if err != nil {
		return fmt.Errorf("body read: %w", err)
	}

	var event struct {
		Ref        string `json:"ref"`
		Repository struct {
			CloneURL string `json:"clone_url"`
		} `json:"repository"`
	}
	err = json.NewDecoder(bytes.NewReader(requestBody)).Decode(&event)
	if err != nil {
		http.Error(w, fmt.Sprintf("invalid request body: %s", err), http.StatusBadRequest)
		return err
	}

	if event.Ref != path.Join("refs", "heads", auth.branch) {
		code := http.StatusUnauthorized
		if strings.Contains(r.Header.Get("User-Agent"), "GitHub-Hookshot") {
			// GitHub has no way to restrict branches for a webhook, and responding with 401
			// for every non-pages branch makes the "Recent Deliveries" tab look awful.
			code = http.StatusOK
		}
		http.Error(w,
			fmt.Sprintf("ref %s not in allowlist [refs/heads/%v]", event.Ref, auth.branch),
			code)
		return nil
	}

	repoURL := event.Repository.CloneURL
	if err := AuthorizeRepository(repoURL, auth); err != nil {
		return err
	}

	if checkDryRun(w, r) {
		return nil
	}

	resultChan := make(chan UpdateResult, 1)
	go func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, time.Duration(config.Limits.UpdateTimeout))
		defer cancel()

		principal := GetPrincipal(r.Context())
		principal.RepoUrl = &repoURL

		result := UpdateFromRepository(ctx, site, repoURL, auth.branch, UpdateOptions{})
		resultChan <- result
		observeSiteUpdate("webhook", &result)
	}(context.WithoutCancel(r.Context()))

	var result UpdateResult
	select {
	case result = <-resultChan:
	case <-requestTimer.C:
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprintf(w, "updating (taking longer than %s)", requestTimeout)
		return nil
	}

	switch result.outcome {
	case UpdateError:
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, "update error: %s\n", result.err)
	case UpdateTimeout:
		w.WriteHeader(http.StatusGatewayTimeout)
		fmt.Fprintln(w, "update timeout")
	case UpdateNoChange:
		fmt.Fprintln(w, "unchanged")
	case UpdateCreated:
		fmt.Fprintln(w, "created")
	case UpdateReplaced:
		fmt.Fprintln(w, "replaced")
	case UpdateDeleted:
		fmt.Fprintln(w, "deleted")
	}
	if result.manifest != nil {
		report := GetProblemReport(result.manifest.Problems)
		if len(report) > 0 {
			fmt.Fprintln(w, "problems:")
		}
		for _, problem := range report {
			fmt.Fprintf(w, "- %s\n", problem)
		}
	}
	return nil
}

type requestIdKey struct{}

var RequestIdKey = requestIdKey{}

func WithFreshRequestId(ctx context.Context) context.Context {
	requestId := make([]byte, 8)
	rand.Read(requestId)
	return context.WithValue(ctx, RequestIdKey, fmt.Sprintf("%x", requestId))
}

func GetRequestId(ctx context.Context) string {
	if principal, ok := ctx.Value(RequestIdKey).(string); ok {
		return principal
	}
	return ""
}

func ServePages(w http.ResponseWriter, r *http.Request) {
	r = r.WithContext(WithFreshRequestId(r.Context()))
	if !slices.Contains([]string{"HEAD", "GET"}, r.Method) ||
		r.Header.Get("Authorization") != "" ||
		r.Header.Get("Forge-Authorization") != "" {
		// Only authorized requests have their IPs logged; plain HEAD/GET requests of site visitors
		// have IP addresses concealed for privacy regardless of configuration.
		r = r.WithContext(WithPrincipal(r.Context()))
		if config.Audit.IncludeIPs != "" {
			GetPrincipal(r.Context()).IpAddress = new(r.RemoteAddr)
		}
	}
	switch r.Method {
	case "PUT", "PATCH", "POST":
		mediaType := r.Header.Get("Content-Type")
		logc.Println(r.Context(), "pages:", r.Method, r.Host, r.URL, mediaType)
	default:
		logc.Println(r.Context(), "pages:", r.Method, r.Host, r.URL)
	}
	if hostname, err := os.Hostname(); err == nil {
		if region := os.Getenv("PAGES_REGION"); region != "" {
			w.Header().Add("Server", fmt.Sprintf("git-pages (%s; %s)", region, hostname))
			ObserveData(r.Context(), "server.name", hostname, "server.region", region)
		} else {
			w.Header().Add("Server", fmt.Sprintf("git-pages (%s)", hostname))
			ObserveData(r.Context(), "server.name", hostname)
		}
	} else {
		w.Header().Add("Server", "git-pages")
	}
	if !slices.Contains([]string{"GET", "HEAD"}, r.Method) {
		// Expose a header for git-pages-cli (which only cares about one for mutating requests)
		// to work around proxying CDNs like Cloudflare &co.
		w.Header()["X-Server"] = append(w.Header()["X-Server"], w.Header()["Server"]...)
	}
	allowedMethods := []string{"OPTIONS", "HEAD", "GET", "PUT", "PATCH", "DELETE", "POST"}
	if r.Method == "OPTIONS" || !slices.Contains(allowedMethods, r.Method) {
		w.Header().Add("Allow", strings.Join(allowedMethods, ", "))
	}
	err := error(nil)
	switch r.Method {
	// REST API
	case "OPTIONS":
		// no preflight options
	case "HEAD", "GET":
		err = getPage(w, r)
	case "PUT":
		err = putPage(w, r)
	case "PATCH":
		err = patchPage(w, r)
	case "DELETE":
		err = deletePage(w, r)
	// webhook API
	case "POST":
		err = postPage(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		err = fmt.Errorf("method %s not allowed", r.Method)
	}
	if err != nil {
		if _, ok := errors.AsType[names.NameError](err); ok {
			http.Error(w, prettyErrMsg(err), http.StatusBadRequest)
		}
		var authErr AuthError
		if errors.As(err, &authErr) {
			http.Error(w, prettyErrMsg(err), authErr.code)
		}
		var tooLargeErr *http.MaxBytesError
		if errors.As(err, &tooLargeErr) {
			message := "request body too large"
			http.Error(w, message, http.StatusRequestEntityTooLarge)
			err = errors.New(message)
		}
		logc.Warnf(r.Context(), "pages err: %s\n", err)
	}
}
