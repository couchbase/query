//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package util

import (
	"net/url"
	"testing"
)

func TestValidateURLInAllowlist(t *testing.T) {
	tests := []struct {
		name            string
		url             string
		serverAllowlist map[string]any
		allowlist       map[string]any
		wantErr         bool
	}{
		// --- cbRestrictedPaths: blocked regardless of either allowlist ---
		{
			name: "/diag/eval blocked even when all_access true",
			url:  "http://example.com/diag/eval",
			serverAllowlist: map[string]any{
				AllowlistKeyAllAccess: true,
			},
			wantErr: true,
		},
		{
			name: "/diag/eval subpath blocked even when all_access true",
			url:  "http://example.com/diag/eval/something",
			serverAllowlist: map[string]any{
				AllowlistKeyAllAccess: true,
			},
			wantErr: true,
		},
		{
			name: "/diag/eval blocked despite being in allowed_urls",
			url:  "http://example.com/diag/eval",
			serverAllowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"http://example.com/diag/eval"},
			},
			wantErr: true,
		},

		// --- server allowlist checked first ---
		{
			name: "server allowlist permits - allowlist empty",
			url:  "http://example.com/api",
			serverAllowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"http://example.com/api"},
			},
			allowlist: map[string]any{},
			wantErr:   false,
		},
		{
			name: "server allowlist denies but allowlist permits",
			url:  "http://example.com/api",
			serverAllowlist: map[string]any{
				AllowlistKeyAllAccess: false,
			},
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"http://example.com/api"},
			},
			wantErr: false,
		},
		{
			name: "both allowlists deny",
			url:  "http://example.com/api",
			serverAllowlist: map[string]any{
				AllowlistKeyAllAccess: false,
			},
			allowlist: map[string]any{
				AllowlistKeyAllAccess: false,
			},
			wantErr: true,
		},
		{
			name: "server all_access true permits without checking allowlist",
			url:  "http://anything.example.com/any/path",
			serverAllowlist: map[string]any{
				AllowlistKeyAllAccess: true,
			},
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"http://different.com"},
			},
			wantErr: false,
		},

		// --- single allowlist cases (serverAllowlist nil, using allowlist only) ---
		{
			name:            "both nil allowed",
			url:             "http://example.com",
			serverAllowlist: nil,
			allowlist:       nil,
			wantErr:         false,
		},
		{
			name:      "empty allowlist allowed",
			url:       "http://example.com",
			allowlist: map[string]any{},
			wantErr:   false,
		},
		{
			name:      "missing all_access key",
			url:       "http://example.com",
			allowlist: map[string]any{"allowed_urls": []any{"http://example.com"}},
			wantErr:   true,
		},
		{
			name:      "all_access true permits any url",
			url:       "http://anything.example.com/any/path",
			allowlist: map[string]any{AllowlistKeyAllAccess: true},
			wantErr:   false,
		},
		{
			name: "exact url match",
			url:  "http://example.com/api",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"http://example.com/api"},
			},
			wantErr: false,
		},
		{
			name: "path prefix match",
			url:  "http://example.com/api/v1/users",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"http://example.com/api"},
			},
			wantErr: false,
		},
		{
			name: "path prefix does not match partial segment",
			url:  "http://example.com/apikeys",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"http://example.com/api"},
			},
			wantErr: true,
		},
		{
			name: "wildcard host single label",
			url:  "https://api.example.com/v1",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"https://*.example.com/v1"},
			},
			wantErr: false,
		},
		{
			name: "wildcard host base domain denied",
			url:  "https://example.com/v1",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"https://*.example.com/v1"},
			},
			wantErr: true,
		},
		{
			name: "wildcard host multiple labels denied",
			url:  "https://deep.api.example.com/v1",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"https://*.example.com/v1"},
			},
			wantErr: true,
		},
		{
			name: "disallowed url blocks match",
			url:  "http://example.com/api/secret",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:      false,
				AllowlistKeyAllowedURLs:    []any{"http://example.com/api"},
				AllowlistKeyDisallowedURLs: []any{"http://example.com/api/secret"},
			},
			wantErr: true,
		},
		{
			name: "disallowed wildcard blocks subdomain",
			url:  "http://evil.example.com/api",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:      false,
				AllowlistKeyAllowedURLs:    []any{"http://*.example.com/api"},
				AllowlistKeyDisallowedURLs: []any{"http://evil.example.com"},
			},
			wantErr: true,
		},
		{
			name: "scheme mismatch denied",
			url:  "https://example.com/api",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"http://example.com/api"},
			},
			wantErr: true,
		},
		{
			name: "port mismatch denied",
			url:  "http://example.com:9090/api",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"http://example.com:8080/api"},
			},
			wantErr: true,
		},
		{
			name: "port match allowed",
			url:  "http://example.com:8080/api",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"http://example.com:8080/api"},
			},
			wantErr: false,
		},
		{
			name: "unsupported scheme rejected",
			url:  "ftp://example.com/file",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"ftp://example.com/file"},
			},
			wantErr: true,
		},
		{
			name: "slice of strings allowed_urls",
			url:  "http://example.com/path",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []string{"http://example.com/path"},
			},
			wantErr: false,
		},
		{
			name: "empty path pattern matches all paths",
			url:  "http://example.com/any/deep/path",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"http://example.com"},
			},
			wantErr: false,
		},
		{
			name: "non-restricted path on same host is allowed",
			url:  "http://example.com/api",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"http://example.com/api"},
			},
			wantErr: false,
		},

		// --- path traversal via ".." segments must be denied ---
		{
			name: "dotdot traversal escapes allowed prefix",
			url:  "http://127.0.0.1:8091/test/../v1",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"http://127.0.0.1:8091/test"},
			},
			wantErr: true,
		},
		{
			name: "dotdot traversal to restricted path is blocked",
			url:  "http://example.com/safe/../diag/eval",
			allowlist: map[string]any{
				AllowlistKeyAllAccess: true,
			},
			wantErr: true,
		},
		{
			name: "dotdot that stays within allowed prefix is permitted",
			url:  "http://example.com/api/v1/../v2",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"http://example.com/api"},
			},
			wantErr: false,
		},
		{
			name: "dotdot in pattern URL is normalized before matching",
			url:  "http://127.0.0.1:8091/v1",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"http://127.0.0.1:8091/test/../v1"},
			},
			wantErr: false, // pattern normalizes to /v1, exact match
		},
		{
			name: "dotdot in pattern does not grant access to un-normalized prefix",
			url:  "http://127.0.0.1:8091/test/sub",
			allowlist: map[string]any{
				AllowlistKeyAllAccess:   false,
				AllowlistKeyAllowedURLs: []any{"http://127.0.0.1:8091/test/../v1"},
			},
			wantErr: true, // pattern normalizes to /v1, /test/sub does not match
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateURLInAllowlist(tc.url, tc.serverAllowlist, tc.allowlist)
			if (err != nil) != tc.wantErr {
				t.Errorf("ValidateURLInAllowlist(%q) error=%v, wantErr=%v", tc.url, err, tc.wantErr)
			}
		})
	}
}

func TestWildcardHostMatch(t *testing.T) {
	tests := []struct {
		input   string
		pattern string
		want    bool
	}{
		{"example.com", "example.com", true},
		{"Example.COM", "example.com", true},
		{"api.example.com", "*.example.com", true},
		{"www.example.com", "*.example.com", true},
		{"example.com", "*.example.com", false},
		{"deep.api.example.com", "*.example.com", false},
		{"other.com", "*.example.com", false},
		{"api.example.com", "api.example.com", true},
		{"www.example.com", "api.example.com", false},
	}

	for _, tc := range tests {
		got := wildcardHostMatch(tc.input, tc.pattern)
		if got != tc.want {
			t.Errorf("wildcardHostMatch(%q, %q) = %v, want %v", tc.input, tc.pattern, got, tc.want)
		}
	}
}

func TestPathPrefixMatch(t *testing.T) {
	tests := []struct {
		input  string
		prefix string
		want   bool
	}{
		{"/api/v1", "/api", true},
		{"/api", "/api", true},
		{"/apikeys", "/api", false},
		{"/api/", "/api", true},
		{"/other", "/api", false},
		{"/anything", "", true},
		{"/anything", "/", true},
		{"/api/v1/users", "/api/v1", true},
	}

	for _, tc := range tests {
		got := PathPrefixMatch(tc.input, tc.prefix)
		if got != tc.want {
			t.Errorf("pathPrefixMatch(%q, %q) = %v, want %v", tc.input, tc.prefix, got, tc.want)
		}
	}
}

func TestParseAndValidateURLNormalisedPath(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"http://h:8091", "http://h:8091"},
		{"https://h", "https://h"},
		{"http://h:8091?x=1", "http://h:8091?x=1"},
		{"http://h:8091/", "http://h:8091/"},
		{"http://h:8091/diag/eval", "http://h:8091/diag/eval"},
		{"http://h:8091/diag/%65val", "http://h:8091/diag/eval"},
		{"http://h:8091/diag/e%76al", "http://h:8091/diag/eval"},
		{"http://h:8091/%64iag/eval/", "http://h:8091/diag/eval/"},
		{"http://h:8091/diag//eval", "http://h:8091/diag/eval"},
		{"http://h:8091/a/../diag/eval", "http://h:8091/diag/eval"},
		{"http://h:8091/a/%2e%2e/diag/eval", "http://h:8091/diag/eval"},
		{"http://h:8091/a/%2E%2e/diag/eval", "http://h:8091/diag/eval"},
		{"http://h:8091/%2e%2e/%2e%2e/diag/eval", "http://h:8091/diag/eval"},
		{"http://h:8091/diag/%2e/eval", "http://h:8091/diag/eval"},
		{"http://h:8091/a/b/%2e", "http://h:8091/a/b/"},
		{"http://h:8091/a/b/%2e%2e", "http://h:8091/a/"},
		// %2F is part of a segment: it stays escaped and is not a separator
		{"http://h:8091/diag%2Feval", "http://h:8091/diag%2Feval"},
		{"http://h:8091/diag%2feval", "http://h:8091/diag%2Feval"},
		// escaped reserved characters are not the bare characters: sent as written
		{"http://h:8091/a;b%3Bc", "http://h:8091/a;b%3Bc"},
		{"http://h:8091/c%2B%2B", "http://h:8091/c%2B%2B"},
		{"http://h:8091/c%2b%2b", "http://h:8091/c%2B%2B"},
		{"http://h:8091/a%2Cb", "http://h:8091/a%2Cb"},
		{"http://h:8091/k%3Ax%40y%26z%3D", "http://h:8091/k%3Ax%40y%26z%3D"},
		{"http://h:8091/a+b,c;d=e", "http://h:8091/a+b,c;d=e"},
		{"http://h:8091/%7Euser/%41-%5F", "http://h:8091/~user/A-_"},
		{"http://h:8091/x%c3%a9", "http://h:8091/x%C3%A9"},
		// one level of unescaping only, as the server does
		{"http://h:8091/diag/%2565val", "http://h:8091/diag/%2565val"},
		{"http://h:8091/a%20b/c?x=%65&y=1", "http://h:8091/a%20b/c?x=%65&y=1"},
		{"http://h:8091/api/%73ecret/", "http://h:8091/api/secret/"},
	}
	for _, c := range cases {
		u, err := ParseAndValidateURL(c.in)
		if err != nil {
			t.Errorf("%s: unexpected error %v", c.in, err)
			continue
		}
		if got := u.String(); got != c.want {
			t.Errorf("%s: got %s, want %s", c.in, got, c.want)
		}
	}

	if _, err := ParseAndValidateURL("http://h:8091/diag/%zzval"); err == nil {
		t.Errorf("invalid escape: expected an error")
	}
}

func TestRestrictedURLEscapedPath(t *testing.T) {
	restricted := []string{
		"http://h:8091/diag/eval",
		"http://h:8091/diag/eval/",
		"http://h:8091/diag/%65val",
		"http://h:8091/diag/e%76al",
		"http://h:8091/%64%69%61%67/%65%76%61%6c",
		"http://h:8091/a/%2e%2e/diag/eval",
		"http://h:8091/diag/./eval",
		"http://h:8091/diag/%2e/eval",
		"http://h:8091/diag/ev%61l?x=1",
	}
	allowed := []string{
		"http://h:8091/diag/evaluate",
		"http://h:8091/diag%2Feval",
		"http://h:8091/diag/%2565val",
		"http://h:8091/pools/default",
	}
	all := map[string]any{AllowlistKeyAllAccess: true}
	for _, s := range restricted {
		u, err := ParseAndValidateURL(s)
		if err != nil {
			t.Errorf("%s: unexpected error %v", s, err)
			continue
		}
		if !IsRestrictedURL(u) {
			t.Errorf("%s: IsRestrictedURL = false (sent as %s)", s, u.String())
		}
		if ValidateURLInAllowlist(s, all, nil) == nil {
			t.Errorf("%s: ValidateURLInAllowlist allowed a restricted URL", s)
		}
	}
	for _, s := range allowed {
		u, err := ParseAndValidateURL(s)
		if err != nil {
			t.Errorf("%s: unexpected error %v", s, err)
			continue
		}
		if IsRestrictedURL(u) {
			t.Errorf("%s: unexpected restriction", s)
		}
		if err := ValidateURLInAllowlist(s, all, nil); err != nil {
			t.Errorf("%s: unexpected error %v", s, err)
		}
	}
}

func TestAllowlistEscapedPath(t *testing.T) {
	cases := []struct {
		allowed    []any
		disallowed []any
		url        string
		allow      bool
	}{
		{[]any{"http://h/api/"}, []any{"http://h/api/secret/"}, "http://h/api/public/x", true},
		{[]any{"http://h/api/"}, []any{"http://h/api/secret/"}, "http://h/api/secret/x", false},
		{[]any{"http://h/api/"}, []any{"http://h/api/secret/"}, "http://h/api/%73ecret/x", false},
		{[]any{"http://h/api/"}, []any{"http://h/api/secret/"}, "http://h/api/secre%74/x", false},
		{[]any{"http://h/api/"}, []any{"http://h/api/secret/"}, "http://h/api/%2e/secret/x", false},
		{[]any{"http://h/api/"}, []any{"http://h/api/secret/"}, "http://h/api/x/%2e%2e/secret/x", false},
		// escaped entry in the disallowed list, plain request
		{[]any{"http://h/api/"}, []any{"http://h/api/%73ecret/"}, "http://h/api/secret/x", false},
		// escaped entry in the allowed list, plain request
		{[]any{"http://h/%61pi/"}, nil, "http://h/api/x", true},
		// ".." must not climb out of an allowed prefix
		{[]any{"http://h/api/"}, nil, "http://h/api/%2e%2e/other", false},
		{[]any{"http://h/api/"}, nil, "http://h/api/../other", false},
		// a different segment name stays different
		{[]any{"http://h/api/"}, []any{"http://h/api/secret/"}, "http://h/api/%2573ecret/x", true},
		{[]any{"http://h/api"}, nil, "http://h/apikeys", false},
		// the disallowed list compares fully decoded segments, in both escape directions
		{[]any{"http://h/"}, []any{"http://h/a;b/"}, "http://h/a%3Bb/x", false},
		{[]any{"http://h/"}, []any{"http://h/a%3Bb/"}, "http://h/a;b/x", false},
		{[]any{"http://h/"}, []any{"http://h/c++/"}, "http://h/c%2B%2B/x", false},
		// as ns_server: %2F is not a separator
		{[]any{"http://h/"}, []any{"http://h/a/b/"}, "http://h/a%2Fb/x", true},
		{[]any{"http://h/"}, []any{"http://h/a%2Fb/"}, "http://h/a/b/x", true},
		// the allowed list compares the normalised form, as sent
		{[]any{"http://h/a%3Bb/"}, nil, "http://h/a%3bb/x", true},
		{[]any{"http://h/a%3Bb/"}, nil, "http://h/a;b/x", false},
		{[]any{"http://h/a;b/"}, nil, "http://h/a%3Bb/x", false},
	}
	for _, c := range cases {
		al := map[string]any{
			AllowlistKeyAllAccess:      false,
			AllowlistKeyAllowedURLs:    c.allowed,
			AllowlistKeyDisallowedURLs: c.disallowed,
		}
		err := ValidateURLInAllowlist(c.url, nil, al)
		if (err == nil) != c.allow {
			t.Errorf("allowed %v disallowed %v url %s: allow=%v, err=%v", c.allowed, c.disallowed, c.url, c.allow, err)
		}

		// entries already parsed, as the server stores the cluster lists
		var ap, dp []*url.URL
		for _, s := range c.allowed {
			u, _ := ParseAndValidateURL(s.(string))
			ap = append(ap, u)
		}
		for _, s := range c.disallowed {
			u, _ := ParseAndValidateURL(s.(string))
			dp = append(dp, u)
		}
		al = map[string]any{
			AllowlistKeyAllAccess:      false,
			AllowlistKeyAllowedURLs:    ap,
			AllowlistKeyDisallowedURLs: dp,
		}
		err = ValidateURLInAllowlist(c.url, al, nil)
		if (err == nil) != c.allow {
			t.Errorf("parsed entries: allowed %v disallowed %v url %s: allow=%v, err=%v", c.allowed, c.disallowed, c.url, c.allow, err)
		}
	}
}

func TestCheckURLInAllowlistReturnsCheckedForm(t *testing.T) {
	al := map[string]any{
		AllowlistKeyAllAccess:   false,
		AllowlistKeyAllowedURLs: []any{"http://h/api/"},
	}
	cases := []struct {
		in, want string
	}{
		{"http://h/api/x/%2e%2e/y", "http://h/api/y"},
		{"http://h/api/%7Ex%3b", "http://h/api/~x%3B"},
		{"http://h/api/", "http://h/api/"},
	}
	for _, c := range cases {
		u, err := CheckURLInAllowlist(c.in, nil, al)
		if err != nil {
			t.Errorf("%s: unexpected error %v", c.in, err)
			continue
		}
		if u.String() != c.want {
			t.Errorf("%s: got %s, want %s", c.in, u.String(), c.want)
		}
	}
	// no allowlist configured: allowed, still returned in the checked form
	if u, err := CheckURLInAllowlist("http://other/%61", nil, nil); err != nil || u.String() != "http://other/a" {
		t.Errorf("no allowlist: got %v, %v", u, err)
	}
	if u, err := CheckURLInAllowlist("http://h/api/%2e%2e/diag/eval", nil, al); err == nil {
		t.Errorf("restricted: expected an error, got %v", u)
	}
	if u, err := CheckURLInAllowlist("http://h/other", nil, al); err == nil || u != nil {
		t.Errorf("not allowed: got %v, %v", u, err)
	}
}
