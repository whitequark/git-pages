package git_pages

import (
	"bytes"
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

	"codeberg.org/git-pages/git-pages/src/archive"
	"codeberg.org/git-pages/git-pages/src/logc"
	"codeberg.org/git-pages/git-pages/src/model"
	"codeberg.org/git-pages/git-pages/src/names"
	"codeberg.org/git-pages/git-pages/src/storage"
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

func writeError(w http.ResponseWriter, code int, cause string, args ...any) error {
	w.WriteHeader(code)
	err := fmt.Errorf(cause, args...)
	fmt.Fprintf(w, "%s\n", err)
	return err
}

func writeRedirect(w http.ResponseWriter, code int, path string) error {
	w.Header().Set("Location", path)
	w.WriteHeader(code)
	fmt.Fprintf(w, "see %s\n", path)
	return nil
}

// The `clauspost/compress/zstd` package recommends reusing a decompressor to avoid repeated
// allocations of internal buffers.
var zstdDecoder, _ = zstd.NewReader(nil)

func getPage(w http.ResponseWriter, r *http.Request) error {
	var err error
	var sitePath string
	var manifest model.Manifest
	var metadata storage.ManifestMetadata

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
		manifest model.Manifest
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
		manifest, metadata, err := dataStorage.GetManifest(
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
				var projectManifest model.Manifest
				var projectMetadata storage.ManifestMetadata
				projectManifest, projectMetadata, err = dataStorage.GetManifest(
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
	if !manifest.IsValid() && (err == nil || errors.Is(err, ErrObjectNotFound)) {
		result := <-indexManifestCh
		manifest, metadata, err = result.manifest, result.metadata, result.err
		if !manifest.IsValid() && (err == nil || errors.Is(err, ErrObjectNotFound)) {
			if fallback != nil {
				logc.Printf(r.Context(), "fallback: %s via %s", domain, config.Fallback.ProxyTo)
				fallback.ServeHTTP(w, r)
				return nil
			} else {
				writeError(w, http.StatusNotFound, "site not found")
				return nil // don't escalate
			}
		}
	}
	if err != nil {
		ObserveError(err) // report and escalate storage error
		return writeError(w, http.StatusInternalServerError, "internal server error (%s)", err)
	}

	if r.Header.Get("Origin") != "" {
		// allow JavaScript code to access responses (including errors) even across origins
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}

	if sitePath == ".git-pages" {
		// metadata directory name shouldn't be served even if present in site manifest
		writeError(w, http.StatusNotFound, "not found")
		return nil // don't escalate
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
			_, err := AuthorizeMetadataRetrieval(r, manifest.HasBasicAuth())
			if err != nil {
				return err
			}

			var contentType string
			var content []byte
			switch metadataPath {
			case "manifest.json":
				contentType = "application/protobuf+json; charset=utf-8"
				content = manifest.EncodeJSON()
			case "manifest.pb":
				contentType = "application/protobuf"
				content = manifest.Encode()
			}

			w.Header().Add("Content-Type", contentType)
			w.Header().Add("Last-Modified", lastModified)
			w.Header().Add("ETag", fmt.Sprintf("\"%s-manifest\"", metadata.ETag))
			w.WriteHeader(http.StatusOK)
			w.Write(content)
			return nil

		case metadataPath == "archive.tar":
			// same as above
			_, err := AuthorizeMetadataRetrieval(r, manifest.HasBasicAuth())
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
			var mediaType model.MediaType
			switch negotiated {
			case "", "identity":
				mediaType = archive.MediaTypeTar
			case "gzip":
				mediaType = archive.MediaTypeTarGzip
			case "zstd":
				mediaType = archive.MediaTypeTarZstd
			}
			return archive.Collect(r.Context(), mediaType, w,
				dataStorage, manifest, metadata)

		case metadataPath == "archive.zip":
			// same as above
			_, err := AuthorizeMetadataRetrieval(r, manifest.HasBasicAuth())
			if err != nil {
				return err
			}

			w.Header().Add("Content-Type", "application/zip")
			w.Header().Add("Last-Modified", lastModified)
			w.Header().Add("ETag", fmt.Sprintf("\"%s-archive\"", metadata.ETag))
			w.Header().Add("Transfer-Encoding", "chunked")
			w.WriteHeader(http.StatusOK)
			return archive.Collect(r.Context(), archive.MediaTypeZip, w,
				dataStorage, manifest, metadata)

		default:
			writeError(w, http.StatusNotFound, "not found")
			return nil // don't escalate
		}
	}

	// First: Apply redirects. This has the disadvantage that certain combinations of rewrite rules
	// and basic authorization rules can leak the (non-)existence of paths protected by basic
	// authorization. There is no reasonable way to prevent this, and in any case, we clearly
	// describe basic authorization as "not a security mechanism" in git-pages.
	//
	// Note that the combination of rewrite rules and header or basic authorization rules is
	// not necessarily obvious. Both _redirects rules and _headers rules apply to _request URL_,
	// even in presence of rewrites.
	entryPath := sitePath
	entry := model.Entry{}
	file := (*model.FileEntry)(nil)
	appliedRedirect := false
	status := http.StatusOK
	for {
		endsInSlash := false
		entryPath, endsInSlash = strings.CutSuffix(entryPath, "/")
		if entryPath, err = manifest.ExpandSymlink(entryPath); err != nil {
			return writeError(w, http.StatusInternalServerError, "%w", err) // symlink loop
		}
		entry = manifest.GetEntry(entryPath)
		if entry.IsValid() && entry.AsFile() != nil && endsInSlash {
			entry = model.Entry{} // not a directory
		}
		if !appliedRedirect {
			redirectKind := model.RedirectAny
			if entry.IsValid() {
				redirectKind = model.RedirectForce
			}
			redirectURL, redirectStatus := model.ApplyRedirectRules(
				manifest.IterRedirects(), redirectKind, r)
			if redirectStatus >= 300 && redirectStatus <= 399 {
				return writeRedirect(w, redirectStatus, redirectURL.String())
			} else if redirectURL != nil {
				// Target URLs have an absolute path, but we need a relative path to search for
				// an entry.
				redirectPath, redirectOk := strings.CutPrefix(redirectURL.Path, projectPathPrefix)
				if !redirectOk {
					return writeError(w, http.StatusNotFound, "invalid redirect")
				}
				entryPath = redirectPath
				status = redirectStatus
				// Apply user redirects at most once; if something ends in a loop, it should be
				// the user agent, not the pages server.
				appliedRedirect = true
				continue
			}
		}
		if !entry.IsValid() {
			status = http.StatusNotFound
			if entryPath != notFoundPage {
				entryPath = notFoundPage
				continue
			} else {
				writeError(w, http.StatusNotFound, "not found")
				return nil // don't escalate
			}
		} else if entry.Mode() == model.Mode_File {
			file = entry.AsFile()
			if gitHash := file.GitHash(); gitHash.IsValid() {
				eTag := fmt.Sprintf(`"%s"`, gitHash)
				if r.Header.Get("If-None-Match") == eTag {
					w.WriteHeader(http.StatusNotModified)
					return nil
				} else {
					w.Header().Set("ETag", eTag)
				}
			}
		} else if entry.Mode() == model.Mode_Dir {
			if strings.HasSuffix(r.URL.Path, "/") {
				entryPath = path.Join(entryPath, "index.html")
				continue
			} else {
				// redirect from `dir` to `dir/`, otherwise when `dir/index.html` is served,
				// links in it will have the wrong base URL
				newURL := *r.URL
				newURL.Path += "/"
				return writeRedirect(w, http.StatusFound, newURL.String())
			}
		} else if entry.Mode() == model.Mode_Symlink {
			return fmt.Errorf("unexpected symlink")
		}
		break
	}

	headersPolicy := model.HeadersPolicy{
		AllowHeaders:   config.Limits.AllowedCustomHeaders,
		AllowBasicAuth: config.Limits.AllowBasicAuth,
	}
	// Headers and basic authorization are matched against the original request URL.
	headersMatchURL := (&url.URL{Host: r.Host}).ResolveReference(r.URL)

	// Second: Apply basic authorization rules. This is done before ever looking at the content
	// or its custom headers, to avoid leaking any more data than we inherently do due to redirects
	// being processed first.
	authorized, err := model.ApplyBasicAuthRules(&headersPolicy, manifest.IterBasicAuth(), r)
	if err != nil {
		// See comment below for the error case under `ApplyHeaderRules`.
		return writeError(w, http.StatusInternalServerError, "%w", err)
	} else if !authorized {
		w.Header().Set("WWW-Authenticate", `Basic charset="UTF-8"`)
		w.WriteHeader(http.StatusUnauthorized)
		return nil
	}

	// Third: Negotiate encoding. We want to send encoded bodies whenever the user agent supports
	// it to reduce server load; virtually all browsers will accept Zstandard. This also sets
	// content type.
	acceptedEncodings := ParseAcceptEncodingHeader(r.Header.Get("Accept-Encoding"))
	w.Header().Add("Vary", "Accept-Encoding")
	fileEncoding := file.Encoding().String()
	offeredEncodings := slices.Compact([]string{fileEncoding, model.Encoding_Identity.String()})
	if file.ContentType().IsValid() {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Type", file.ContentType().String())
	} else {
		// If Content-Type is unset, http.ServeContent will try to sniff the file contents.
		// That won't work if it's compressed, so decompress the file. (This only applies to
		// legacy manifests; all newly uploaded files have Content-Type set.)
		offeredEncodings = []string{model.Encoding_Identity.String()}
	}
	negotiatedEncoding := acceptedEncodings.Negotiate(offeredEncodings...)
	if !slices.Contains(offeredEncodings, negotiatedEncoding) {
		serveEncodingCount.
			With(prometheus.Labels{"transform": fileEncoding, "negotiated": "failure"}).
			Inc()
		w.Header().Set("Accept-Encoding", strings.Join(offeredEncodings, ", "))
		return writeError(w, http.StatusNotAcceptable,
			"no supported content encodings (Accept-Encoding: %s)",
			r.Header.Get("Accept-Encoding"))
	} else {
		serveEncodingCount.
			With(prometheus.Labels{"transform": fileEncoding, "negotiated": negotiatedEncoding}).
			Inc()
	}
	if negotiatedEncoding != model.Encoding_Identity.String() {
		// Set Content-Length ourselves since http.ServeContent only sets it if Content-Encoding
		// is not set, or if it's a range request.
		w.Header().Set("Content-Length", strconv.FormatUint(file.EncodedSize().Bytes(), 10))
		w.Header().Set("Content-Encoding", negotiatedEncoding)
	}

	// Fourth: Apply header rules.
	customHeaders, err := model.ApplyHeaderRules(
		&headersPolicy, manifest.IterHeaders(), headersMatchURL)
	if err != nil {
		// This is an "internal server error" from an HTTP point of view, but also
		// either an issue with the site or a misconfiguration from our point of view.
		// Since it's not a problem with the server we don't observe the error.
		//
		// Note that this behavior is different from a site upload with a malformed
		// `_headers` file (where it is semantically ignored); this is because a broken
		// upload is something the uploader can notice and fix, but a change in server
		// configuration is something they are unaware of and won't be notified of.
		return writeError(w, http.StatusInternalServerError, "%w", err)
	} else {
		// If the header has passed all of our stringent, deny-by-default checks, it means
		// it's good enough to overwrite whatever was our builtin option (if any).
		maps.Copy(w.Header(), customHeaders)
	}

	// Finally, read and serve the entry data.
	reader, err := file.Read(r.Context(), dataStorage, model.Encoding(negotiatedEncoding))
	if err != nil {
		ObserveError(err) // report and escalate storage error
		return writeError(w, http.StatusInternalServerError, "internal server error: %s\n", err)
	}

	if status != http.StatusOK {
		// If redirect rules use a non-OK status, don't use http.ServeContent as it may have
		// to write its own header depending on how negotiation goes.
		w.WriteHeader(status)
		io.Copy(w, reader)
	} else {
		if _, hasCacheControl := w.Header()["Cache-Control"]; !hasCacheControl {
			// Consider content fresh for 60 seconds (the same as the freshness interval of
			// manifests in the S3 backend), and use stale content anyway as long as it's not
			// older than a hour; while it is cheap to handle If-Modified-Since queries
			// server-side, on the client `max-age=0, must-revalidate` causes every resource
			// to block the page load every time.
			w.Header().Set("Cache-Control", "max-age=60, stale-while-revalidate=3600")
			// See https://web.dev/articles/stale-while-revalidate for details.
		}

		if seekReader, ok := reader.(io.ReadSeekCloser); ok {
			// http.ServeContent handles conditional requests and range requests, but requires
			// the ability to seek. This is available for entries that have a random access media
			// type.
			http.ServeContent(w, r, entryPath, metadata.LastModified, seekReader)
		} else {
			// To avoid occupying RAM with the result of decompression of a potentially very large
			// compressed stream, we decompress directly into the response.
			io.Copy(w, reader)
		}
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

	switch r.Header.Get("If-None-Problems") {
	case "*":
		opts.problems = model.ProblemScope_All
	case "":
		opts.problems = model.ProblemScope_None
		// Legacy header; deprecated and will be removed.
		switch r.Header.Get("If-Problems") {
		case "", "*":
			opts.problems = model.ProblemScope_None
		case "none":
			opts.problems = model.ProblemScope_All
		default:
			http.Error(w, "malformed If-Problems: header", http.StatusBadRequest)
			return
		}
		/*
			To uncomment before v0.12:
			if header := "If-Problems"; r.Header.Get(header) != "" {
				writeError(w, http.StatusBadRequest, "unsupported precondition %s", header)
			}
		*/
	default:
		http.Error(w, "malformed If-None-Problems: header", http.StatusBadRequest)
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
			writeError(w, http.StatusBadRequest, "unsupported precondition %s", header)
			return nil
		}
	}

	site, err := GetSite(r)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(config.Limits.UpdateTimeout))
	defer cancel()

	mediaType := model.ContentType(r.Header.Get("Content-Type")).MediaType()
	switch mediaType {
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

		webhookRepoURL := string(requestBody)
		if err := AuthorizeRepository(webhookRepoURL, auth); err != nil {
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

		repoURL := Must(url.Parse(webhookRepoURL))
		result = UpdateFromRepository(ctx, site, repoURL, branch, opts)

	default:
		auth, err := AuthorizeUpdateFromArchive(r)
		if err != nil {
			return err
		}

		principal := GetPrincipal(r.Context())
		copyForgeAuthToPrincipal(principal, auth)

		forgeRepoURL := auth.ForgeRepoURL()

		opts, ok := getUpdateOptions(w, r, auth)
		if !ok {
			return nil
		}

		if checkDryRun(w, r) {
			return nil
		}

		// request body contains archive
		repoURL := Must(url.Parse(forgeRepoURL))
		result = UpdateFromArchive(ctx, site, repoURL, mediaType, r.Body, opts)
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

	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(config.Limits.UpdateTimeout))
	defer cancel()

	mediaType := model.ContentType(r.Header.Get("Content-Type")).MediaType()
	result := PartialUpdateFromArchive(ctx, site, mediaType, r.Body, opts)
	return reportUpdateResult(w, r, result)
}

func reportUpdateResult(w http.ResponseWriter, r *http.Request, result UpdateResult) error {
	var errUnresolvedRef model.UnresolvedRefError
	var errEscalatedProblems model.EscalatedProblemsError

	if result.outcome == UpdateError && errors.As(result.err, &errUnresolvedRef) {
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
			for _, missingRef := range errUnresolvedRef.Objects() {
				fmt.Fprintln(w, missingRef)
			}
			return nil
		case "text/plain":
			// handled below
		}
	}

	switch result.outcome {
	case UpdateError:
		if errors.Is(result.err, model.ErrSiteTooLarge) {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		} else if errors.Is(result.err, storage.ErrManifestTooLarge) {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		} else if errors.Is(result.err, archive.ErrArchiveFormat) {
			w.WriteHeader(http.StatusUnsupportedMediaType)
		} else if archive.IsArchiveError(result.err) {
			w.WriteHeader(http.StatusUnprocessableEntity)
		} else if errors.Is(result.err, ErrRepositoryTooLarge) {
			w.WriteHeader(http.StatusUnprocessableEntity)
		} else if errors.Is(result.err, model.ErrFileNotFound) {
			w.WriteHeader(http.StatusUnprocessableEntity)
		} else if errors.Is(result.err, model.ErrNotDirectory) {
			w.WriteHeader(http.StatusUnprocessableEntity)
		} else if errors.Is(result.err, ErrPreconditionFailed) {
			w.WriteHeader(http.StatusPreconditionFailed)
		} else if errors.Is(result.err, ErrWriteConflict) {
			w.WriteHeader(http.StatusConflict)
		} else if errors.Is(result.err, ErrDomainFrozen) {
			w.WriteHeader(http.StatusForbidden)
		} else if errors.As(result.err, &errUnresolvedRef) {
			w.WriteHeader(http.StatusUnprocessableEntity)
		} else if errors.As(result.err, &errEscalatedProblems) {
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
	if result.manifest.IsValid() {
		if source := result.manifest.Source(); source.Commit.IsValid() {
			fmt.Fprintln(w, source.Commit)
		} else {
			fmt.Fprintln(w, "(archive)")
		}
		for problem := range result.manifest.IterProblems() {
			fmt.Fprintln(w, problem)
		}
	} else if result.err != nil {
		fmt.Fprintln(w, result.err)
		for problem := range errEscalatedProblems.IterProblems() {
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

	if err = dataStorage.DeleteManifest(r.Context(), site, ModifyManifestOptions{}); err != nil {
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

	cloneRepoURL := event.Repository.CloneURL
	if err := AuthorizeRepository(cloneRepoURL, auth); err != nil {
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
		principal.RepoUrl = &cloneRepoURL

		repoURL := Must(url.Parse(cloneRepoURL))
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
	if result.manifest.IsValid() && result.manifest.HasProblems(model.ProblemScope_All) {
		fmt.Fprintf(w, "problems:\n")
		for problem := range result.manifest.IterProblems() {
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
		if errAuth, ok := errors.AsType[AuthError](err); ok {
			http.Error(w, prettyErrMsg(err), errAuth.code)
		}
		if _, ok := errors.AsType[names.NameError](err); ok {
			http.Error(w, prettyErrMsg(err), http.StatusBadRequest)
		}
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			err = writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		}
		logc.Warnf(r.Context(), "pages err: %s\n", err)
	}
}
