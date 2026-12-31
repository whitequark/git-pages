package model

import (
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strings"

	"codeberg.org/git-pages/go-headers"
)

var ErrHeaderNotAllowed = errors.New("custom header not allowed")
var ErrBasicAuthNotAllowed = errors.New("basic authorization not allowed")

const HeadersFileName string = "_headers"

type HeadersPolicy struct {
	// List of allowed custom headers.
	AllowHeaders []string
	// Whether basic authorization (using the Basic-Auth pseudo-header) is allowed.
	AllowBasicAuth bool
}

// Lifted from https://docs.netlify.com/manage/routing/headers/, except for Set-Cookie
// the rationale for which does not apply in our environment.
var unsafeHeaders []string = []string{
	"Accept-Ranges",
	"Age",
	"Allow",
	"Alt-Svc",
	"Connection",
	"Content-Encoding",
	"Content-Length",
	"Content-Range",
	"Date",
	"Location", // use _redirects instead
	"Server",
	"Trailer",
	"Transfer-Encoding",
	"Upgrade",
}

// isHeaderAllowed validates a custom header (except pseudo-headers) against policy.
func isHeaderAllowed(policy *HeadersPolicy, headerName string) error {
	headerName = textproto.CanonicalMIMEHeaderKey(headerName)
	switch {
	case slices.Contains(unsafeHeaders, headerName):
		return errors.New("fundamentally unsafe")
	case !slices.Contains(policy.AllowHeaders, headerName):
		return errors.New("not allowlisted")
	default:
		return nil
	}
}

func validateHeaderRule(policy *HeadersPolicy, rule *headers.Rule) error {
	url, err := url.Parse(rule.Path)
	if err != nil {
		return fmt.Errorf("malformed path")
	}
	if url.Scheme != "" {
		return fmt.Errorf("path must not contain a scheme")
	}
	if !strings.HasPrefix(url.Path, "/") {
		return fmt.Errorf("path must start with a /")
	}
	// Per Netlify documentation:
	// > Wildcards (*) can be used at any place inside of a path segment to match any character.
	// However, we currently do not implement this, for simplicity. Instead we implement a strict
	// subset of the syntactically allowed wildcards.
	if strings.Contains(url.Path, "*") && !strings.HasSuffix(url.Path, "/*") {
		return fmt.Errorf("splat * must be its own final segment of the path")
	}
	// Note that this isn't our only line of defense against forbidden headers;
	// the purpose of this check is just to inform the uploader of a problem.
	// If the validation rules change after a manifest is uploaded, we could
	// still end up attempting to serve a forbidden header.
	for header := range rule.Headers {
		switch header {
		case "Basic-Auth":
			if !policy.AllowBasicAuth {
				return fmt.Errorf("rule sets header %q (forbidden by policy)", header)
			}
		default:
			if err := isHeaderAllowed(policy, header); err != nil {
				return fmt.Errorf("rule sets header %q (%s)", header, err)
			}
		}
	}
	return nil
}

func matchHeaderRules[T any](getPath func(T) string, rules iter.Seq[T], url *url.URL) *T {
	fromSegments := PathSegments(url.Path)
next:
	for rule := range rules {
		// check if the rule matches url
		ruleURL, err := url.Parse(getPath(rule))
		if err != nil {
			panic(err)
		}
		ruleSegments := PathSegments(ruleURL.Path)
		if ruleSegments[len(ruleSegments)-1] != "*" {
			if len(ruleSegments) < len(fromSegments) {
				continue
			}
		}
		for index, ruleFromSegment := range ruleSegments {
			if ruleFromSegment == "*" {
				break
			} else if len(fromSegments) <= index {
				continue next
			} else if fromSegments[index] != ruleFromSegment {
				continue next
			}
		}
		return &rule
	}
	return nil
}

func ApplyHeaderRules(
	policy *HeadersPolicy, rules iter.Seq[headers.Rule], url *url.URL,
) (
	setHeaders http.Header, err error,
) {
	setHeaders = http.Header{}
	getPath := func(rule headers.Rule) string { return rule.Path }
	if rule := matchHeaderRules(getPath, rules, url); rule != nil {
		// the rule has matched url, validate headers against up-to-date policy
		for name, values := range rule.Headers {
			if err := isHeaderAllowed(policy, name); err != nil {
				return nil, fmt.Errorf("%w: %s", ErrHeaderNotAllowed, err)
			}
			for _, value := range values {
				setHeaders.Add(name, value)
			}
		}
	}
	return
}

// Note that `Basic-Auth:` is not a security mechanism; it is provided on a best-effort basis
// and not expected to be resistant against malicious misuse.
func ApplyBasicAuthRules(
	policy *HeadersPolicy, rules iter.Seq[BasicAuthRule], r *http.Request,
) (
	accessOk bool, err error,
) {
	getPath := func(rule BasicAuthRule) string { return rule.Path }
	if rule := matchHeaderRules(getPath, rules, matchURL(r)); rule != nil {
		// a rule applies, check that basic auth is still allowed
		if !policy.AllowBasicAuth {
			// basic auth configured in the past but not allowed any more
			return false, ErrBasicAuthNotAllowed
		}
		if username, password, ok := r.BasicAuth(); ok {
			// request has credentials, check them
			for _, credential := range rule.Credentials {
				if credential.Username == username && credential.Password == password {
					// authorized!
					return true, nil
				}
			}
		}
		// request has no credentials, unauthorized
		return false, nil
	} else {
		// no rules apply, authorized by default
		return true, nil
	}
}
