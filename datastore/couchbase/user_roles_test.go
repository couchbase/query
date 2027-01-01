//  Copyright 2026-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"sync"
	"testing"

	"github.com/couchbase/query/datastore"
	cb "github.com/couchbase/query/primitives/couchbase"
)

// The user as ns_server returns it: its own roles merged with the roles of its groups.
const _ROLES_TEST_USER = `{"id":"u1","domain":"local","name":"User One","locked":true,"temporary_password":true,"groups":["g1","g2"],"roles":[` +
	`{"role":"query_select","bucket_name":"b","scope_name":"*","collection_name":"*","origins":[{"type":"group","name":"g1"}]},` +
	`{"role":"query_insert","bucket_name":"b","scope_name":"*","collection_name":"*","origins":[{"type":"group","name":"g1"},{"type":"user"}]},` +
	`{"role":"data_reader","bucket_name":"b","scope_name":"s","collection_name":"c","origins":[{"type":"user"}]},` +
	`{"role":"query_update","bucket_name":"b","scope_name":"s","collection_name":"*"},` +
	`{"role":"query_delete","bucket_name":"b","scope_name":"s","collection_name":"c","origins":[{"type":"group","name":"g1"},{"type":"group","name":"g2"}]},` +
	`{"role":"admin","origins":[{"type":"group","name":"g2"}]}]}`

// A fake ns_server: it serves the user and records what is written back.
func rolesTestServer(t *testing.T) (*store, func() url.Values) {
	var mu sync.Mutex
	var put url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/settings/rbac/users":
			io.WriteString(w, "["+_ROLES_TEST_USER+"]")
		case r.Method == "GET" && r.URL.Path == "/settings/rbac/users/local/u1":
			io.WriteString(w, _ROLES_TEST_USER)
		case r.Method == "PUT" && r.URL.Path == "/settings/rbac/users/local/u1":
			body, _ := io.ReadAll(r.Body)
			v, err := url.ParseQuery(string(body))
			if err != nil {
				t.Errorf("bad PUT body %q: %v", body, err)
			}
			mu.Lock()
			put = v
			mu.Unlock()
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	s := &store{}
	s.client.BaseURL, _ = url.Parse(srv.URL)
	return s, func() url.Values {
		mu.Lock()
		defer mu.Unlock()
		return put
	}
}

func checkRolesTestUser(t *testing.T, how string, u *datastore.User) {
	expRoles := []datastore.Role{
		{Name: "query_select", Target: "b", Inherited: true},
		{Name: "query_insert", Target: "b"},
		{Name: "data_reader", Target: "b:s:c"},
		{Name: "query_update", Target: "b:s"},
		{Name: "query_delete", Target: "b:s:c", Inherited: true},
		{Name: "admin", Inherited: true},
	}
	if !reflect.DeepEqual(u.Roles, expRoles) {
		t.Errorf("%s: roles\n got %+v\nwant %+v", how, u.Roles, expRoles)
	}
	if expGroups := []string{"g1", "g2"}; !reflect.DeepEqual(u.Groups, expGroups) {
		t.Errorf("%s: groups %v, want %v", how, u.Groups, expGroups)
	}
	expRoleGroups := map[datastore.Role][]string{
		{Name: "query_select", Target: "b"}:     {"g1"},
		{Name: "query_insert", Target: "b"}:     {"g1"},
		{Name: "query_delete", Target: "b:s:c"}: {"g1", "g2"},
		{Name: "admin"}:                         {"g2"},
	}
	if !reflect.DeepEqual(u.RoleGroups, expRoleGroups) {
		t.Errorf("%s: role groups\n got %v\nwant %v", how, u.RoleGroups, expRoleGroups)
	}
}

// Writing a user back must keep its own roles with their full target, leave out the roles
// of its groups and keep its groups.
func checkRolesTestPut(t *testing.T, how string, put url.Values) {
	if got, want := put.Get("roles"), "query_insert[b],data_reader[b:s:c],query_update[b:s]"; got != want {
		t.Errorf("%s: roles written %q, want %q", how, got, want)
	}
	if got, want := put.Get("groups"), "g1,g2"; got != want {
		t.Errorf("%s: groups written %q, want %q", how, got, want)
	}
	// MB-77037
	if put.Get("locked") != "true" || put.Get("temporaryPassword") != "true" {
		t.Errorf("%s: locked written %q, temporaryPassword %q", how, put.Get("locked"), put.Get("temporaryPassword"))
	}
}

// ALTER USER
func TestGetUserInfoWriteBack(t *testing.T) {
	s, put := rolesTestServer(t)

	u := datastore.User{Id: "u1", Domain: "local"}
	if err := s.GetUserInfo(datastore.NULL_QUERY_CONTEXT, &u); err != nil {
		t.Fatalf("GetUserInfo: %v", err)
	}
	checkRolesTestUser(t, "GetUserInfo", &u)

	u.Password = string([]byte{0})
	if err := s.PutUserInfo(datastore.NULL_QUERY_CONTEXT, &u); err != nil {
		t.Fatalf("PutUserInfo: %v", err)
	}
	checkRolesTestPut(t, "GetUserInfo", put())
}

// GRANT and REVOKE
func TestGetUserInfoAllWriteBack(t *testing.T) {
	s, put := rolesTestServer(t)

	users, err := s.GetUserInfoAll(datastore.NULL_QUERY_CONTEXT)
	if err != nil {
		t.Fatalf("GetUserInfoAll: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("GetUserInfoAll: %d users, want 1", len(users))
	}
	checkRolesTestUser(t, "GetUserInfoAll", &users[0])

	users[0].Password = string([]byte{0})
	if err := s.PutUserInfo(datastore.NULL_QUERY_CONTEXT, &users[0]); err != nil {
		t.Fatalf("PutUserInfo: %v", err)
	}
	checkRolesTestPut(t, "GetUserInfoAll", put())
}

// Catalog and credential store roles keep their source type and target through cbUser, and
// only the user's own ones are written back, to the field of their source.
func TestUserRolesSourceTypes(t *testing.T) {
	u := cbUser(&cb.User{Id: "u1", Domain: "local", Roles: []cb.Role{
		{Role: "external_catalog_reader", CatalogName: "cat1", Origins: []cb.RoleOrigin{{Type: "group", Name: "g1"}}},
		{Role: "credential_consumer", CredentialId: "cred1", Origins: []cb.RoleOrigin{{Type: "user"}}},
		{Role: "query_select_external_catalog", CatalogName: "cat2"},
	}})
	expRoles := []datastore.Role{
		{Name: "external_catalog_reader", Target: "cat1", SourceType: datastore.SOURCE_CATALOG, Inherited: true},
		{Name: "credential_consumer", Target: "cred1", SourceType: datastore.SOURCE_CREDENTIALSTORE},
		{Name: "query_select_external_catalog", Target: "cat2", SourceType: datastore.SOURCE_CATALOG},
	}
	if !reflect.DeepEqual(u.Roles, expRoles) {
		t.Errorf("roles\n got %+v\nwant %+v", u.Roles, expRoles)
	}
	expRoleGroups := map[datastore.Role][]string{
		{Name: "external_catalog_reader", Target: "cat1", SourceType: datastore.SOURCE_CATALOG}: {"g1"},
	}
	if !reflect.DeepEqual(u.RoleGroups, expRoleGroups) {
		t.Errorf("role groups\n got %v\nwant %v", u.RoleGroups, expRoleGroups)
	}

	expPut := []cb.Role{
		{Role: "credential_consumer", SourceType: datastore.SOURCE_CREDENTIALSTORE, CredentialId: "cred1"},
		{Role: "query_select_external_catalog", SourceType: datastore.SOURCE_CATALOG, CatalogName: "cat2"},
	}
	if got := cbUserRoles(u.Roles); !reflect.DeepEqual(got, expPut) {
		t.Errorf("roles to write\n got %+v\nwant %+v", got, expPut)
	}
}
