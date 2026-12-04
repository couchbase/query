//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"net/url"
	"testing"
)

func TestCurlURLCanonicalPath(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"http://h:8091", "http://h:8091/"},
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
		u, err := CurlURLStringToObject(c.in)
		if err != nil {
			t.Errorf("%s: unexpected error %v", c.in, err)
			continue
		}
		if got := u.String(); got != c.want {
			t.Errorf("%s: got %s, want %s", c.in, got, c.want)
		}
	}

	if _, err := CurlURLStringToObject("http://h:8091/diag/%zzval"); err == nil {
		t.Errorf("invalid escape: expected an error")
	}
}

func TestCurlRestrictedURL(t *testing.T) {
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
	for _, s := range restricted {
		u, err := CurlURLStringToObject(s)
		if err != nil {
			t.Errorf("%s: unexpected error %v", s, err)
			continue
		}
		if cbRestrictedURLCheck(u) == nil {
			t.Errorf("%s: expected access to be restricted (sent as %s)", s, u.String())
		}
	}

	allowed := []string{
		"http://h:8091/diag/evaluate",
		"http://h:8091/diag%2Feval",
		"http://h:8091/diag/%2565val",
		"http://h:8091/pools/default",
	}
	for _, s := range allowed {
		u, err := CurlURLStringToObject(s)
		if err != nil {
			t.Errorf("%s: unexpected error %v", s, err)
			continue
		}
		if err := cbRestrictedURLCheck(u); err != nil {
			t.Errorf("%s: unexpected restriction %v", s, err)
		}
	}
}

func TestCurlAllowlistEscapedPath(t *testing.T) {
	toURLs := func(l ...string) []*url.URL {
		out := make([]*url.URL, 0, len(l))
		for _, s := range l {
			u, err := CurlURLStringToObject(s)
			if err != nil {
				t.Fatalf("%s: %v", s, err)
			}
			out = append(out, u)
		}
		return out
	}

	cases := []struct {
		allowed    []string
		disallowed []string
		url        string
		allow      bool
	}{
		{[]string{"http://h/api/"}, []string{"http://h/api/secret/"}, "http://h/api/public/x", true},
		{[]string{"http://h/api/"}, []string{"http://h/api/secret/"}, "http://h/api/secret/x", false},
		{[]string{"http://h/api/"}, []string{"http://h/api/secret/"}, "http://h/api/%73ecret/x", false},
		{[]string{"http://h/api/"}, []string{"http://h/api/secret/"}, "http://h/api/secre%74/x", false},
		{[]string{"http://h/api/"}, []string{"http://h/api/secret/"}, "http://h/api/%2e/secret/x", false},
		{[]string{"http://h/api/"}, []string{"http://h/api/secret/"}, "http://h/api/x/%2e%2e/secret/x", false},
		// escaped entry in the disallowed list, plain request
		{[]string{"http://h/api/"}, []string{"http://h/api/%73ecret/"}, "http://h/api/secret/x", false},
		// escaped entry in the allowed list, plain request
		{[]string{"http://h/%61pi/"}, nil, "http://h/api/x", true},
		// ".." must not climb out of an allowed prefix
		{[]string{"http://h/api/"}, nil, "http://h/api/%2e%2e/other", false},
		{[]string{"http://h/api/"}, nil, "http://h/api/../other", false},
		// a different segment name stays different
		{[]string{"http://h/api/"}, []string{"http://h/api/secret/"}, "http://h/api/%2573ecret/x", true},
		{[]string{"http://h/api"}, nil, "http://h/apikeys", false},
		// the disallowed list compares fully decoded segments, in both escape directions
		{[]string{"http://h/"}, []string{"http://h/a;b/"}, "http://h/a%3Bb/x", false},
		{[]string{"http://h/"}, []string{"http://h/a%3Bb/"}, "http://h/a;b/x", false},
		{[]string{"http://h/"}, []string{"http://h/c++/"}, "http://h/c%2B%2B/x", false},
		{[]string{"http://h/"}, []string{"http://h/a/b/"}, "http://h/a%2Fb/x", true},
		{[]string{"http://h/"}, []string{"http://h/a%2Fb/"}, "http://h/a/b/x", true},
		// the allowed list compares the normalised form, as sent
		{[]string{"http://h/a%3Bb/"}, nil, "http://h/a%3bb/x", true},
		{[]string{"http://h/a%3Bb/"}, nil, "http://h/a;b/x", false},
		{[]string{"http://h/a;b/"}, nil, "http://h/a%3Bb/x", false},
	}
	for _, c := range cases {
		list := map[string]interface{}{
			"all_access":                  false,
			"allowed_transformed_urls":    toURLs(c.allowed...),
			"disallowed_transformed_urls": toURLs(c.disallowed...),
		}
		u, err := CurlURLStringToObject(c.url)
		if err != nil {
			t.Errorf("%s: unexpected error %v", c.url, err)
			continue
		}
		err = allowlistCheck(list, u)
		if (err == nil) != c.allow {
			t.Errorf("allowed %v disallowed %v url %s (sent as %s): allow=%v, err=%v",
				c.allowed, c.disallowed, c.url, u.String(), c.allow, err)
		}
	}
}
