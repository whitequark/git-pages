package model

import (
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"codeberg.org/git-pages/git-pages/src/names"
	"codeberg.org/git-pages/go-redirects"
)

const RedirectsFileName string = "_redirects"

var allowedRedirectsHTTPStatuses []int = []int{
	http.StatusOK,
	http.StatusMovedPermanently,
	http.StatusFound,
	http.StatusSeeOther,
	http.StatusTemporaryRedirect,
	http.StatusPermanentRedirect,
	http.StatusForbidden,
	http.StatusNotFound,
	http.StatusGone,
	http.StatusTeapot,
	http.StatusUnavailableForLegalReasons,
}

func validateRedirectRule(project names.Project, rule *redirects.Rule) error {
	if len(rule.Params) > 0 {
		return fmt.Errorf("rules with parameters are not supported")
	}
	if !slices.Contains(allowedRedirectsHTTPStatuses, rule.Status) {
		return fmt.Errorf("rule cannot use status %d: must be in %v",
			rule.Status, allowedRedirectsHTTPStatuses)
	}
	fromURL, err := url.Parse(rule.From)
	if err != nil {
		return fmt.Errorf("malformed 'from' URL")
	}
	if fromURL.Scheme != "" {
		return fmt.Errorf("'from' URL must not include a scheme")
	}
	if !strings.HasPrefix(fromURL.Path, "/") {
		return fmt.Errorf("'from' URL path must start with a /")
	}
	if strings.Contains(fromURL.Path, "*") && !strings.HasSuffix(fromURL.Path, "/*") {
		return fmt.Errorf("splat * must be its own final segment of the path")
	}
	toURL, err := url.Parse(rule.To)
	if err != nil {
		return fmt.Errorf("malformed 'to' URL")
	}
	if !(rule.Status >= 300 && rule.Status <= 399) {
		if toURL.Host != "" {
			return fmt.Errorf("'to' URL may only include a hostname for 3xx status rules")
		}
		if !strings.HasPrefix(toURL.Path, "/") {
			return fmt.Errorf("'to' URL path must start with a / for non-3xx status rules")
		}
	}
	// After v0.9.1, we've changed the redirect handling so that the 'to' URL for a rewrite rule
	// must be a valid URL pointing to this site, rather than a valid path within the manifest
	// (which was the old, incorrect interpretation). This broke every SPA on git-pages that was
	// deployed to a non-index project. Unfortunately, we can't do much more than diagnosing
	// the problematic pattern at deploy time.
	if rule.Status == http.StatusOK && !project.IsIndex() && toURL.Host == "" &&
		!strings.HasPrefix(toURL.Path, fmt.Sprintf("/%s/", project)) {
		return fmt.Errorf("'to' URL must start with '/%s/' for a 200 status rule", project)
	}
	return nil
}

func toOrFromComponent(to, from string) string {
	if to == "" {
		return from
	} else {
		return to
	}
}

type RedirectMode int

const (
	RedirectAny RedirectMode = iota
	RedirectNormal
	RedirectForce
)

func applyRedirectRules(
	rules iter.Seq[redirects.Rule], mode RedirectMode, fromURL *url.URL,
) (
	ruleIndex int, toURL *url.URL, status int,
) {
	fromSegments := PathSegments(fromURL.Path)
	ruleIndex = -1
next:
	for rule := range rules {
		ruleIndex += 1
		switch {
		case mode == RedirectNormal && rule.Force:
			continue
		case mode == RedirectForce && !rule.Force:
			continue
		}
		// check if the rule matches fromURL
		ruleFromURL := must(url.Parse(rule.From)) // pre-validated in validateRedirectRule)
		if ruleFromURL.Scheme != "" && ruleFromURL.Scheme != fromURL.Scheme {
			continue
		}
		if ruleFromURL.Host != "" && ruleFromURL.Host != fromURL.Hostname() {
			continue
		}
		ruleFromSegments := PathSegments(ruleFromURL.Path)
		splatSegments := []string{}
		if ruleFromSegments[len(ruleFromSegments)-1] != "*" {
			if len(ruleFromSegments) < len(fromSegments) {
				continue
			}
		}
		for index, ruleFromSegment := range ruleFromSegments {
			if ruleFromSegment == "*" {
				splatSegments = fromSegments[index:]
				break
			}
			if len(fromSegments) <= index {
				continue next
			}
			if fromSegments[index] != ruleFromSegment {
				continue next
			}
		}
		// the rule has matched fromURL, figure out where to redirect
		ruleToURL := must(url.Parse(rule.To)) // pre-validated in validateRedirectRule
		toSegments := []string{}
		for _, ruleToSegment := range PathSegments(ruleToURL.Path) {
			if ruleToSegment == ":splat" {
				toSegments = append(toSegments, splatSegments...)
			} else {
				toSegments = append(toSegments, ruleToSegment)
			}
		}
		toURL = &url.URL{
			Scheme:   toOrFromComponent(ruleToURL.Scheme, fromURL.Scheme),
			Host:     toOrFromComponent(ruleToURL.Host, fromURL.Host),
			Path:     "/" + strings.Join(toSegments, "/"),
			RawQuery: toOrFromComponent(ruleToURL.RawQuery, fromURL.RawQuery),
			Fragment: toOrFromComponent(ruleToURL.Fragment, fromURL.Fragment),
		}
		status = int(rule.Status)
		return
	}
	// no redirect found
	ruleIndex = -1
	return
}

func ApplyRedirectRules(
	rules iter.Seq[redirects.Rule], mode RedirectMode, r *http.Request,
) (
	toURL *url.URL, status int,
) {
	// Accept an http.Request for consistency with [ApplyHeaderRules].
	_, toURL, status = applyRedirectRules(rules, mode, matchURL(r))
	return
}

func redirectHasSplat(rule *redirects.Rule) bool {
	ruleFromURL, _ := url.Parse(rule.From) // pre-validated in [validateRedirectRule]
	ruleFromSegments := PathSegments(ruleFromURL.Path)
	return slices.Contains(ruleFromSegments, "*")
}

// lintRedirects checks for common mistakes that result in invalid redirects.
func (m Manifest) lintRedirects(project names.Project) {
	// This function has O(mn) complexity, but pre-filtering the rules should make it cheaper.
	allRules := []redirects.Rule{}
	lintRules := []redirects.Rule{}
	for rule := range m.IterRedirects() {
		allRules = append(allRules, rule)
		if !redirectHasSplat(&rule) {
			lintRules = append(lintRules, rule)
		}
	}
	for path, entry := range m.IterEntries(IterEntries_External) {
		entryURL := must(url.Parse(fmt.Sprintf("/%s", path)))
		if project != names.IndexProject {
			entryURL = must(url.Parse(fmt.Sprintf("/%s/%s", project, path)))
		}
		// Check if the entry URL would trigger a non-forced redirect if the entry didn't exist.
		// If the redirect matches exactly one URL (i.e. has no splat) then it will never be
		// triggered and an issue is reported; if the index has a splat, it will always be possible
		// to trigger it, as it matches an infinite number of URLs.
		index, _, status := applyRedirectRules(slices.Values(lintRules), RedirectNormal, entryURL)
		if index != -1 {
			entryDesc := entry.Mode().Description()
			m.AddRuleProblem(RedirectsFileName, index,
				"rule shadowed by %s %q; remove the %s or use a %d! forced redirect instead",
				entryDesc,
				path,
				entryDesc,
				status,
			)
		}
	}
}
