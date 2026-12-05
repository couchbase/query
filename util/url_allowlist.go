//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package util

import (
	"fmt"
	"net/url"
	"strings"
)

// AllowlistKeys are the recognised keys in the allowlist map.
const (
	AllowlistKeyAllAccess      = "all_access"
	AllowlistKeyAllowedURLs    = "allowed_urls"
	AllowlistKeyDisallowedURLs = "disallowed_urls"
)

// cbRestrictedPaths lists URL paths that Couchbase unconditionally blocks,
// regardless of the allowlist configuration. Each entry is a list of decoded
// path segments.
var cbRestrictedPaths = [][]string{
	{"diag", "eval"},
}

// IsRestrictedURL reports whether u matches any of the Couchbase restricted
// paths defined in cbRestrictedPaths. Returns true if the URL should be blocked
// regardless of allowlist configuration.
//
// The fully decoded path segments are compared, as a server such as ns_server
// sees them when it routes the request, so every way of writing a restricted
// path is caught.
func IsRestrictedURL(u *url.URL) bool {
	segs := decodedPathSegments(u)
	for _, restricted := range cbRestrictedPaths {
		if hasSegmentPrefix(segs, restricted) {
			return true
		}
	}
	return false
}

// ValidateURLInAllowlist reports whether urlStr is permitted by either
// serverAllowlist or allowlist, checking serverAllowlist first.
//
// Allowlist map keys (same for both maps):
//
//	"all_access"       bool  – if true every URL is permitted; no further checks.
//	"allowed_urls"     []any – patterns a URL must match (strings or *url.URL).
//	"disallowed_urls"  []any – patterns that explicitly block a URL (strings or *url.URL).
//
// URL pattern matching rules (applied to both lists):
//   - Scheme and host must match exactly, unless the host pattern begins with "*.".
//   - A host pattern "*.example.com" matches any single-label subdomain:
//     "api.example.com", "www.example.com" – but NOT "example.com" itself,
//     and NOT "deep.api.example.com" (only one wildcard label is supported).
//   - Path matching uses prefix semantics: a pattern path "/api" permits
//     "/api", "/api/v1", "/api/v1/users" but not "/apikeys".
//   - Paths are normalised (see normalizeURLPath). allowed_urls compares the
//     normalised paths, which is the form the request is sent in.
//     disallowed_urls compares the fully decoded path segments, so that every
//     way of writing a disallowed path is denied.
//   - User-info in the pattern is only checked when it is non-empty; an empty
//     pattern user-info matches any (or no) credentials in the input URL.
//
// Evaluation order:
//  1. URL fails to parse or uses an unsupported scheme → denied.
//  2. URL path matches cbRestrictedPaths → denied (overrides all_access in both maps).
//  3. Both maps are nil or empty → allowed (no policy configured).
//  4. serverAllowlist permits the URL → allowed.
//  5. allowlist permits the URL → allowed.
//  6. Neither map permits → denied.
func ValidateURLInAllowlist(urlStr string, serverAllowlist, allowlist map[string]any) error {
	_, err := CheckURLInAllowlist(urlStr, serverAllowlist, allowlist)
	return err
}

// CheckURLInAllowlist is ValidateURLInAllowlist, and also returns the URL in
// the form that was checked (see ParseAndValidateURL). Send that URL rather
// than urlStr, so that the URL checked is the URL sent.
func CheckURLInAllowlist(urlStr string, serverAllowlist, allowlist map[string]any) (*url.URL, error) {
	inputURL, err := ParseAndValidateURL(urlStr)
	if err != nil {
		return nil, err
	}

	// cbRestrictedPaths are blocked regardless of any allowlist configuration.
	if IsRestrictedURL(inputURL) {
		return nil, fmt.Errorf("access restricted - %v", urlStr)
	}

	var lastErr error
	var checked bool
	for _, al := range []map[string]any{serverAllowlist, allowlist} {
		if len(al) == 0 {
			continue
		}
		checked = true
		if err := checkAllowlist(inputURL, urlStr, al); err == nil {
			return inputURL, nil
		} else {
			lastErr = err
		}
	}
	if !checked {
		return inputURL, nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("URL %q is not in the allowed list", urlStr)
}

// checkAllowlist tests inputURL against a single allowlist map.
// Returns nil if the URL is permitted, or a non-nil error if denied or the map
// is unusable (missing 'all_access', etc.). Callers must not pass nil or empty maps.
func checkAllowlist(inputURL *url.URL, urlStr string, allowlist map[string]any) error {
	if len(allowlist) == 0 {
		return fmt.Errorf("allowed list is empty")
	}

	allAccess, ok := allowlist[AllowlistKeyAllAccess]
	if !ok {
		return fmt.Errorf("'all_access' field missing from allowed list")
	}
	allAccessBool, ok := allAccess.(bool)
	if !ok {
		return fmt.Errorf("'all_access' must be a boolean value")
	}
	if allAccessBool {
		return nil
	}

	if raw, ok := allowlist[AllowlistKeyDisallowedURLs]; ok {
		patterns, err := toURLPatterns(raw)
		if err != nil {
			return fmt.Errorf("invalid disallowed_urls: %v", err)
		}
		if urlMatchesAny(inputURL, patterns, true) {
			return fmt.Errorf("URL %q is explicitly disallowed", urlStr)
		}
	}

	if raw, ok := allowlist[AllowlistKeyAllowedURLs]; ok {
		patterns, err := toURLPatterns(raw)
		if err != nil {
			return fmt.Errorf("invalid allowed_urls: %v", err)
		}
		if urlMatchesAny(inputURL, patterns, false) {
			return nil
		}
	}

	return fmt.Errorf("URL %q is not in the allowed list", urlStr)
}

// ParseAndValidateURL parses urlStr, verifies it uses http or https, has a
// non-empty host, and normalises the path (see normalizeURLPath).
// It is the canonical entry point for turning a raw URL string into a
// *url.URL ready for allowlist evaluation or credential endpoint use.
// Send the returned URL, not urlStr, so that the URL checked is the URL sent.
func ParseAndValidateURL(urlStr string) (*url.URL, error) {
	u, err := url.Parse(urlStr)
	if err != nil {
		return nil, fmt.Errorf("invalid URL %q: %v", urlStr, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("unsupported scheme %q in URL %q (only http/https allowed)", u.Scheme, urlStr)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("missing host in URL %q", urlStr)
	}
	return normalizeURL(u)
}

// normalizeURL returns a copy of u with its path cleaned by JoinPath() and
// then normalised by normalizeURLPath. An empty path stays empty.
func normalizeURL(u *url.URL) (*url.URL, error) {
	if u.EscapedPath() == "" {
		n := *u
		return &n, nil
	}
	n := u.JoinPath()
	if err := normalizeURLPath(n); err != nil {
		return nil, fmt.Errorf("invalid URL %q: %v", u.String(), err)
	}
	return n, nil
}

// normalizeURLPath puts the escaped path of u in the normal form of RFC 3986
// section 6.2.2: escapes of unreserved characters (A-Z a-z 0-9 - . _ ~) are
// decoded, the hex digits of the other escapes are upper-cased, and dot
// segments and empty segments are removed. Escapes of reserved characters such
// as %2F, %3B and %2B are kept: they do not mean the bare character.
func normalizeURLPath(u *url.URL) error {
	escaped := u.EscapedPath()
	if escaped == "" {
		return nil
	}

	segs := strings.Split(escaped, "/")
	out := make([]string, 0, len(segs))
	trailing := false
	for _, s := range segs {
		n, err := normalizePathSegment(s)
		if err != nil {
			return err
		}
		trailing = false
		switch n {
		case "":
		case ".":
			trailing = true
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
			trailing = true
		default:
			out = append(out, n)
		}
	}
	if strings.HasSuffix(escaped, "/") {
		trailing = true
	}

	rawPath := "/" + strings.Join(out, "/")
	if trailing && len(out) > 0 {
		rawPath += "/"
	}
	path, err := url.PathUnescape(rawPath)
	if err != nil {
		return fmt.Errorf("invalid escape sequence in path")
	}
	u.Path = path
	u.RawPath = rawPath

	// the path checked must be the path sent
	if u.EscapedPath() != rawPath {
		return fmt.Errorf("unsupported path")
	}
	return nil
}

func normalizePathSegment(s string) (string, error) {
	if strings.IndexByte(s, '%') < 0 {
		return s, nil
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			b.WriteByte(s[i])
			continue
		}
		if i+2 >= len(s) || !isHexDigit(s[i+1]) || !isHexDigit(s[i+2]) {
			return "", fmt.Errorf("invalid escape sequence in path")
		}
		c := unhexDigit(s[i+1])<<4 | unhexDigit(s[i+2])
		if isUnreservedChar(c) {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteString(strings.ToUpper(s[i+1 : i+3]))
		}
		i += 2
	}
	return b.String(), nil
}

func isHexDigit(c byte) bool {
	return ('0' <= c && c <= '9') || ('a' <= c && c <= 'f') || ('A' <= c && c <= 'F')
}

func unhexDigit(c byte) byte {
	switch {
	case '0' <= c && c <= '9':
		return c - '0'
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}

func isUnreservedChar(c byte) bool {
	return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9') ||
		c == '-' || c == '.' || c == '_' || c == '~'
}

// decodedPathSegments splits the escaped path of u on "/" and fully unescapes
// each segment, as servers such as ns_server do when they route a request.
// Empty segments are dropped. An escaped "/" stays inside its segment.
func decodedPathSegments(u *url.URL) []string {
	segs := strings.Split(u.EscapedPath(), "/")
	out := make([]string, 0, len(segs))
	for _, s := range segs {
		if s == "" {
			continue
		}
		if d, err := url.PathUnescape(s); err == nil {
			s = d
		}
		out = append(out, s)
	}
	return out
}

// hasSegmentPrefix reports whether the first segments of path are the
// segments of prefix.
func hasSegmentPrefix(path, prefix []string) bool {
	if len(prefix) > len(path) {
		return false
	}
	for i := range prefix {
		if path[i] != prefix[i] {
			return false
		}
	}
	return true
}

// toURLPatterns converts raw (string, *url.URL, or []any of either) into a slice
// of *url.URL patterns.  Items that cannot be parsed are returned as an error.
// Every returned URL has its path normalised as ParseAndValidateURL does.
func toURLPatterns(raw any) ([]*url.URL, error) {
	parse := func(s string) (*url.URL, error) {
		u, err := url.Parse(s)
		if err != nil {
			return nil, err
		}
		return normalizeURL(u)
	}
	switch v := raw.(type) {
	case []*url.URL:
		out := make([]*url.URL, len(v))
		for i, u := range v {
			n, err := normalizeURL(u)
			if err != nil {
				return nil, fmt.Errorf("cannot normalise pattern[%d] %q: %v", i, u.String(), err)
			}
			out[i] = n
		}
		return out, nil
	case *url.URL:
		n, err := normalizeURL(v)
		if err != nil {
			return nil, fmt.Errorf("cannot normalise pattern %q: %v", v.String(), err)
		}
		return []*url.URL{n}, nil
	case string:
		u, err := parse(v)
		if err != nil {
			return nil, fmt.Errorf("cannot parse pattern %q: %v", v, err)
		}
		return []*url.URL{u}, nil
	case []any:
		out := make([]*url.URL, 0, len(v))
		for i, item := range v {
			switch iv := item.(type) {
			case *url.URL:
				n, err := normalizeURL(iv)
				if err != nil {
					return nil, fmt.Errorf("cannot normalise pattern[%d] %q: %v", i, iv.String(), err)
				}
				out = append(out, n)
			case string:
				u, err := parse(iv)
				if err != nil {
					return nil, fmt.Errorf("cannot parse pattern[%d] %q: %v", i, iv, err)
				}
				out = append(out, u)
			default:
				return nil, fmt.Errorf("pattern[%d] has unsupported type %T", i, item)
			}
		}
		return out, nil
	case []string:
		out := make([]*url.URL, 0, len(v))
		for i, s := range v {
			u, err := parse(s)
			if err != nil {
				return nil, fmt.Errorf("cannot parse pattern[%d] %q: %v", i, s, err)
			}
			out = append(out, u)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported pattern list type %T", raw)
	}
}

// urlMatchesAny returns true if inputURL matches any of the given patterns.
// decoded selects the path comparison: see urlMatchesPattern.
func urlMatchesAny(inputURL *url.URL, patterns []*url.URL, decoded bool) bool {
	for _, p := range patterns {
		if urlMatchesPattern(inputURL, p, decoded) {
			return true
		}
	}
	return false
}

// urlMatchesPattern checks whether inputURL satisfies pattern p.
//
// Matching rules:
//   - Scheme must be identical.
//   - Host is matched with wildcardHostMatch (supports "*.suffix" prefix wildcard).
//   - User-info in p is only checked when non-empty.
//   - Path: with decoded = false, the normalised paths are checked with
//     PathPrefixMatch (use it to allow). With decoded = true, the fully decoded
//     path segments are compared, which matches more (use it to deny).
func urlMatchesPattern(inputURL, p *url.URL, decoded bool) bool {
	if inputURL.Scheme != p.Scheme {
		return false
	}

	if !wildcardHostMatch(inputURL.Hostname(), p.Hostname()) {
		return false
	}

	// Port: if the pattern specifies a port the input must carry the same port.
	if pPort := p.Port(); pPort != "" {
		if inputURL.Port() != pPort {
			return false
		}
	}

	// User-info: only enforced when the pattern carries credentials.
	if pUser := p.User.String(); pUser != "" {
		if inputURL.User.String() != pUser {
			return false
		}
	}

	if decoded {
		return hasSegmentPrefix(decodedPathSegments(inputURL), decodedPathSegments(p))
	}
	return PathPrefixMatch(inputURL.EscapedPath(), p.EscapedPath())
}

// wildcardHostMatch reports whether inputHost matches patternHost.
//
// If patternHost starts with "*." it is treated as a single-label prefix wildcard:
//   - "*.example.com" matches "api.example.com" and "www.example.com".
//   - It does NOT match "example.com" (the base domain itself).
//   - It does NOT match "deep.api.example.com" (multiple extra labels).
//
// Otherwise an exact case-insensitive comparison is performed.
func wildcardHostMatch(inputHost, patternHost string) bool {
	patternHost = strings.ToLower(patternHost)
	inputHost = strings.ToLower(inputHost)

	if !strings.HasPrefix(patternHost, "*.") {
		return inputHost == patternHost
	}

	// patternHost is of the form "*.suffix"
	suffix := patternHost[1:] // includes the leading "."

	if !strings.HasSuffix(inputHost, suffix) {
		return false
	}

	// The label before the suffix must be a single label (no dots).
	label := inputHost[:len(inputHost)-len(suffix)]
	return label != "" && !strings.Contains(label, ".")
}

// PathPrefixMatch reports whether inputPath starts with prefixPath using
// path-segment semantics, preventing "/test" from incorrectly matching
// "/testsuite".
//
// Rules:
//   - If prefixPath is empty or "/", every inputPath is considered a match.
//   - Exact match always qualifies.
//   - A partial prefix match is valid only when the next character in inputPath
//     is "/" (i.e., the prefix ends on a segment boundary).
func PathPrefixMatch(inputPath, prefixPath string) bool {
	if prefixPath == "" || prefixPath == "/" {
		return true
	}

	if !strings.HasPrefix(inputPath, prefixPath) {
		return false
	}

	// Exact match.
	if len(inputPath) == len(prefixPath) {
		return true
	}

	// Prefix must end at a segment boundary.
	// If prefixPath already ends with "/" the HasPrefix check is sufficient.
	if strings.HasSuffix(prefixPath, "/") {
		return true
	}

	// Otherwise the next character must be "/".
	return inputPath[len(prefixPath)] == '/'
}
