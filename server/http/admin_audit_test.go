//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package http

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/couchbase/query/audit"
	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/primitives/couchbase"
)

type auditTestStore struct {
	datastore.Datastore
	deny bool
}

func (this *auditTestStore) Authorize(_ *auth.Privileges, creds *auth.Credentials) errors.Error {
	user, _, _ := creds.HttpRequest.BasicAuth()
	creds.AuthenticatedUsers = auth.AuthenticatedUsers{"local:" + user}
	if !this.deny {
		return nil
	}
	return errors.NewDatastoreAuthorizationError(nil)
}

// A GET is audited with the event of its endpoint, also when it is refused, unless another query node sent it (MB-77114)
func TestAdminGetAudit(t *testing.T) {
	defer datastore.SetDatastore(datastore.GetDatastore())
	store := &auditTestStore{}
	datastore.SetDatastore(store)
	endpoint := &HttpEndpoint{}

	for name, tc := range map[string]struct {
		handler func(*HttpEndpoint, http.ResponseWriter, *http.Request, *audit.ApiAuditFields) (interface{}, errors.Error)
		event   uint32
	}{
		"tasks":        {doTasksIndex, audit.API_ADMIN_INDEXES_TASKS},
		"transactions": {doTransactionsIndex, audit.API_ADMIN_INDEXES_TRANSACTIONS},
		"sequences":    {doSequenceIndex, audit.API_ADMIN_SEQUENCES},
		"sequence":     {doSequence, audit.API_ADMIN_SEQUENCES},
	} {
		for _, c := range []struct {
			user string
			deny bool
			want uint32
		}{
			{"ravi", true, tc.event},
			{"ravi", false, tc.event},
			{"@query", false, audit.API_DO_NOT_AUDIT},
		} {
			store.deny = c.deny
			req := httptest.NewRequest("GET", "/admin/x", nil)
			req.SetBasicAuth(c.user, "pw")
			if c.user == "@query" {
				req.Header.Set("User-Agent", couchbase.USER_AGENT)
			}
			af := &audit.ApiAuditFields{}
			_, err := tc.handler(endpoint, httptest.NewRecorder(), req, af)
			if c.deny && err == nil {
				t.Errorf("%s: expected an error", name)
			}
			if af.EventTypeId != c.want {
				t.Errorf("%s, %s, refused %v: got event %v, expected %v", name, c.user, c.deny, af.EventTypeId, c.want)
			}
		}
	}
}
