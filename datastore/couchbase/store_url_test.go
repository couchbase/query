//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"net/url"
	"strings"
	"testing"

	cb "github.com/couchbase/query/primitives/couchbase"
)

// URL() and Id() go to indexers, logs and system keyspaces: no credentials; connectURL() keeps them to reconnect
func TestStoreURLHidesUserInfo(t *testing.T) {
	u, _ := url.Parse("http://user:dummypw@127.0.0.1:8091")
	s := &store{client: cb.Client{BaseURL: u}}

	for name, got := range map[string]string{"URL": s.URL(), "Id": s.Id()} {
		if strings.Contains(got, "dummypw") || strings.Contains(got, "user") {
			t.Errorf("%s() = %q exposes the credentials", name, got)
		}
		if got != "http://127.0.0.1:8091" {
			t.Errorf("%s() = %q, want http://127.0.0.1:8091", name, got)
		}
	}
	// a reconnect installs a new BaseURL: URL() follows it
	u2, _ := url.Parse("http://user:dummypw@127.0.0.2:8091")
	s.client.BaseURL = u2
	if got := s.URL(); got != "http://127.0.0.2:8091" {
		t.Errorf("URL() after reconnect = %q, want http://127.0.0.2:8091", got)
	}
	if got := s.connectURL(); got != "http://user:dummypw@127.0.0.2:8091" {
		t.Errorf("connectURL() = %q lost the credentials needed to reconnect", got)
	}
}
