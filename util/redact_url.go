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
	"strings"
)

// schemes of the datastore, configstore and accounting store URIs that name no server, so carry no
// credentials
var _LOCAL_STORE_SCHEMES = map[string]bool{"file": true, "dir": true, "mock": true, "stub": true, "gometrics": true}

// URLWithoutUserInfo returns s with any "user:password@" removed from its authority, so that a URL
// carrying credentials (e.g. a standalone -datastore http://user:pass@host:8091) can be logged or
// returned to clients. Strings that are not URLs, or have no userinfo, are returned unchanged.
func URLWithoutUserInfo(s string) string {
	stripped, _ := splitURLUserInfo(s)
	return stripped
}

// splitURLUserInfo returns s without its userinfo, and the userinfo as it appears in s ("user:pass@"),
// or s and "" if s has none.
func splitURLUserInfo(s string) (string, string) {
	start := 0 // where the authority starts
	if i := strings.Index(s, "://"); i >= 0 {
		start = i + 3
	} else if strings.HasPrefix(s, "//") {
		start = 2
	}

	u, err := url.Parse(s)
	if err == nil && u.User != nil {
		raw := ""
		end := strings.IndexAny(s[start:], "/?#")
		if end < 0 {
			end = len(s) - start
		}
		if at := strings.LastIndexByte(s[start:start+end], '@'); at >= 0 {
			raw = s[start : start+at+1]
		}
		u.User = nil
		return u.String(), raw
	}

	// url.Parse found no userinfo, which it also does for a password with an unescaped / ? or #
	// (http://u:12/pw@host parses as host u, port 12, path /pw@host; with a non numeric port it fails)
	// and for no scheme (user:pass@host parses as scheme user, opaque pass@host). Take everything up
	// to the last '@' after the scheme for userinfo. This may take more than the userinfo (an '@' in a
	// path), but never leaves a password in.
	at := strings.LastIndexByte(s[start:], '@')
	if at < 0 {
		return s, ""
	}
	if err == nil && start == 0 && (!strings.Contains(u.Opaque, "@") || _LOCAL_STORE_SCHEMES[u.Scheme]) {
		// no authority (dir:/path/with@sign), or a local store (file:data@2024), not user:pass@host
		return s, ""
	}
	return s[:start] + s[start+at+1:], s[start : start+at+1]
}

// TextWithoutURLUserInfo removes the userinfo of rawURL (escaped or not) from text, for error messages
// that may quote the URL they were given.
func TextWithoutURLUserInfo(text, rawURL string) string {
	stripped, userInfo := splitURLUserInfo(rawURL)
	if userInfo == "" {
		return text
	}
	text = strings.ReplaceAll(text, rawURL, stripped)
	text = strings.ReplaceAll(text, userInfo, "")

	cred := strings.TrimSuffix(userInfo, "@")
	if i := strings.IndexByte(cred, ':'); i >= 0 {
		pw := cred[i+1:]
		pws := []string{pw}
		if dec, err := url.PathUnescape(pw); err == nil && dec != pw {
			pws = append(pws, dec)
		}
		for _, p := range pws {
			text = strings.ReplaceAll(text, cred[:i]+":"+p+"@", "")
			// The bare password, wherever it appears. A password that is also an ordinary word
			// masks that word too ("bad password for user" -> "bad xxxxx for user" when the
			// password is "password"); only for passwords long enough not to garble most text.
			if len(p) >= 4 {
				text = strings.ReplaceAll(text, p, "xxxxx")
			}
		}
	}
	return text
}
