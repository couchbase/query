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

func TestCurlURLCanonicalHost(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		// host names are case-insensitive
		{"http://EXAMPLE.com/", "http://example.com/"},
		{"http://Example.COM:8091/A/b", "http://example.com:8091/A/b"},
		// the default port for the scheme is the same as no port
		{"http://example.com:80/", "http://example.com/"},
		{"https://example.com:443/", "https://example.com/"},
		{"https://EXAMPLE.com:443/x", "https://example.com/x"},
		{"http://example.com:/", "http://example.com/"},
		// other ports are kept, including the other scheme's default
		{"http://example.com:8091/", "http://example.com:8091/"},
		{"http://example.com:443/", "http://example.com:443/"},
		{"https://example.com:80/", "https://example.com:80/"},
		// IPv6 literals keep their brackets and are written in their RFC 5952 form
		{"http://[::1]:80/", "http://[::1]/"},
		{"http://[FE80::1]:8091/", "http://[fe80::1]:8091/"},
		{"http://[0:0:0:0:0:0:0:1]/", "http://[::1]/"},
		{"http://[0:0::1]:/", "http://[::1]/"},
		{"http://[::0001]/", "http://[::1]/"},
		{"http://[2001:DB8:0:0::1]/", "http://[2001:db8::1]/"},
		// an IPv4-mapped IPv6 address is the IPv4 address
		{"http://[::FFFF:7F00:1]/", "http://127.0.0.1/"},
		{"http://[::ffff:127.0.0.1]:8091/", "http://127.0.0.1:8091/"},
		// an IPv6 zone ID keeps its case: interface names are case-sensitive
		{"http://[FE80::1%25EN0]:80/", "http://[fe80::1%25EN0]/"},
		// a port is a number: leading zeros are dropped, then the default port
		{"http://example.com:080/", "http://example.com/"},
		{"https://example.com:0443/", "https://example.com/"},
		{"http://host:08091/secret", "http://host:8091/secret"},
		{"http://[::1]:08091/", "http://[::1]:8091/"},
		{"http://host:1/", "http://host:1/"},
		{"http://host:65535/", "http://host:65535/"},
		// a host name is mapped to ASCII as the HTTP client does before it connects
		{"http://ａｐｉ.example.com/", "http://api.example.com/"},
		{"http://bücher.de/", "http://xn--bcher-kva.de/"},
		// other host names and IPv4 addresses are kept as written
		{"http://example.com./", "http://example.com./"},
		{"http://host123/", "http://host123/"},
		{"http://my_host/", "http://my_host/"},
		{"http://123.example.com/", "http://123.example.com/"},
		{"http://10.0.0.1:8091/", "http://10.0.0.1:8091/"},
		// user information is not part of the host
		{"http://User:Pass@EXAMPLE.com:80/", "http://User:Pass@example.com/"},
	}
	for _, c := range cases {
		u, err := CurlURLStringToObject(c.in)
		if err != nil {
			t.Errorf("%s: unexpected error %v", c.in, err)
			continue
		}
		if got := u.String(); got != c.want {
			t.Errorf("%s: got %s, want %s", c.in, got, c.want)
			continue
		}
		// the request is sent as u.String() and parsed again: that form must not change
		u2, err := CurlURLStringToObject(u.String())
		if err != nil || u2.String() != c.want {
			t.Errorf("%s: canonical form %s is not stable: got %v, %v", c.in, c.want, u2, err)
		}
	}
}

func TestCurlURLInvalidHostPort(t *testing.T) {
	invalid := []string{
		// a URL must have a host
		"http://:8091/",
		"http://:80/",
		"http://:/",
		// the unspecified address is not a destination
		"http://0.0.0.0/",
		"http://0.0.0.0:8091/",
		"http://[::]/",
		"http://[::]:8091/",
		"http://[0:0::0]/",
		"http://[::ffff:0.0.0.0]/",
		// a port is a number from 1 to 65535
		"http://host:0/",
		"http://host:65536/",
		"http://host:99999/",
		"http://host:99999999999999999999/",
		"http://[::1]:0/",
		// a host name that ends in a number must be an IPv4 address in dotted-decimal form
		"http://127.1/",
		"http://2130706433/",
		"http://0x7f.0.0.1/",
		"http://127.000.000.001/",
		"http://127.0.0.1./",
		"http://１２７.１/",
	}
	for _, s := range invalid {
		if u, err := CurlURLStringToObject(s); err == nil {
			t.Errorf("%s: expected an error, got %s", s, u.String())
		}
	}
}

func TestCurlAllowlistHost(t *testing.T) {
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
		// host case
		{[]string{"http://example.com/"}, nil, "http://EXAMPLE.com/x", true},
		{[]string{"http://EXAMPLE.com/"}, nil, "http://example.com/x", true},
		// default port in the request
		{[]string{"http://example.com/"}, nil, "http://example.com:80/x", true},
		{[]string{"https://example.com/"}, nil, "https://Example.com:443/x", true},
		{[]string{"http://example.com/"}, nil, "http://example.com:/x", true},
		// default port in the list entry
		{[]string{"http://example.com:80/"}, nil, "http://example.com/x", true},
		{[]string{"https://example.com:443/"}, nil, "https://example.com/x", true},
		// a port that is not the default stays different
		{[]string{"http://example.com/"}, nil, "http://example.com:8091/x", false},
		{[]string{"http://example.com:443/"}, nil, "http://example.com/x", false},
		{[]string{"https://example.com:443/"}, nil, "https://example.com:8443/x", false},
		// a disallowed entry cannot be bypassed by another form of the same host
		// (each allowed entry is written as the request is, so only the disallowed entry decides)
		{[]string{"https://example.com/"}, []string{"https://example.com:443/secret/"}, "https://example.com/secret/x", false},
		{[]string{"https://example.com:443/"}, []string{"https://EXAMPLE.com/secret/"}, "https://example.com:443/secret/x", false},
		{[]string{"http://Example.com/"}, []string{"http://example.com:80/secret/"}, "http://Example.com/secret/x", false},
		{[]string{"http://example.com/"}, []string{"http://example.com/secret/"}, "http://example.com/public/x", true},
		// an IPv6 literal in the disallowed list written another way
		{[]string{"http://[::1]/"}, []string{"http://[0:0:0:0:0:0:0:1]/secret/"}, "http://[::1]/secret/x", false},
		{[]string{"http://[::1]/"}, []string{"http://[0::1]/secret/"}, "http://[::1]/secret/x", false},
		{[]string{"http://[::1]/"}, []string{"http://[::0001]/secret/"}, "http://[::1]/secret/x", false},
		{[]string{"http://[2001:db8::1]/"}, []string{"http://[2001:DB8:0:0::1]/secret/"}, "http://[2001:db8::1]/secret/x", false},
		{[]string{"http://[::ffff:127.0.0.1]/"}, []string{"http://[::ffff:7f00:1]/secret/"}, "http://[::ffff:127.0.0.1]/secret/x", false},
		{[]string{"http://[::1]/"}, []string{"http://[0:0::1]:80/secret/"}, "http://[::1]/secret/x", false},
		// a request written another way reaches the allowed address
		{[]string{"http://[::1]/"}, nil, "http://[0:0:0:0:0:0:0:1]/x", true},
		// a port written with leading zeros is the same port
		{[]string{"http://host:08091/"}, []string{"http://host:8091/secret/"}, "http://host:08091/secret/x", false},
		{[]string{"http://example.com:080/"}, []string{"http://example.com/secret/"}, "http://example.com:080/secret/x", false},
		{[]string{"https://example.com/"}, []string{"https://example.com/secret/"}, "https://example.com:0443/secret/x", false},
		{[]string{"http://host:8091/"}, nil, "http://host:08091/x", true},
		// an IPv4-mapped IPv6 address is the IPv4 address
		{[]string{"http://[::ffff:127.0.0.1]/"}, []string{"http://127.0.0.1/secret/"}, "http://[::ffff:127.0.0.1]/secret/x", false},
		{[]string{"http://127.0.0.1/"}, nil, "http://[::ffff:7f00:1]/x", true},
		// a host name is compared in the form the HTTP client connects to
		{[]string{"http://ａｐｉ.example.com/"}, []string{"http://api.example.com/secret/"}, "http://ａｐｉ.example.com/secret/x", false},
		{[]string{"http://api.example.com/"}, nil, "http://ＡＰＩ.example.com/x", true},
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
