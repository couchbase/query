//  Copyright 2021-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

// package couchbase provides low level access to the KV store and the orchestrator
package couchbase

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/couchbase/cbauth"
	"github.com/couchbase/query/auth"
)

type User struct {
	Name     string `json:"name"`
	Id       string `json:"id"`
	Domain   string `json:"domain"`
	Roles    []Role `json:"roles"`
	Password string
	Groups   []string `json:"groups"`

	Locked            bool `json:"locked"`
	TemporaryPassword bool `json:"temporary_password"`
}

type Role struct {
	Role           string
	SourceType     string `json:"sourceType"`
	BucketName     string `json:"bucket_name"`
	ScopeName      string `json:"scope_name"`
	CollectionName string `json:"collection_name"`
	CredentialId   string `json:"credential_id"`
	CatalogName    string `json:"catalog_name"`
	// Origins is set by ns_server when reading users: where the user gets the role from,
	// the user itself (type "user") or a group (type "group"). Not sent when writing.
	Origins []RoleOrigin `json:"origins,omitempty"`
}

type RoleOrigin struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

type Group struct {
	Id    string `json:"id"`
	Desc  string `json:"description"`
	Roles []Role `json:"roles"`

	LdapGroupRef string `json:"ldap_group_ref"`
}

// Sample:
// {"role":"admin","name":"Admin","desc":"Can manage ALL cluster features including security.","ce":true}
// {"role":"query_select","bucket_name":"*","name":"Query Select","desc":"Can execute SELECT statement on bucket to retrieve data"}
type RoleDescription struct {
	Role           string
	SourceType     string `json:"sourceType"`
	Name           string
	Desc           string
	Ce             bool
	BucketName     string `json:"bucket_name"`
	ScopeName      string `json:"scope_name"`
	CollectionName string `json:"collection_name"`
	CredentialId   string `json:"credential_id"`
	CatalogName    string `json:"catalog_name"`
}

// Sample:
//
//	[{"id":"ivanivanov","name":"Ivan Ivanov","roles":[{"role":"cluster_admin"},{"bucket_name":"default","role":"bucket_admin"}]},
//	 {"id":"petrpetrov","name":"Petr Petrov","roles":[{"role":"replication_admin"}]}]
func (c *Client) GetUserRoles(cred cbauth.Creds, ctx context.Context) ([]any, error) {
	ret := make([]any, 0, 1)
	err := c.parseURLResponse("/settings/rbac/users", cred, &ret, ctx)
	if err != nil {
		return nil, err
	}

	// Get the configured administrator.
	// Expected result: {"port":8091,"username":"Administrator"}
	adminInfo := make(map[string]any, 2)
	err = c.parseURLResponse("/settings/web", cred, &adminInfo, ctx)
	if err != nil {
		return nil, err
	}

	// Create a special entry for the configured administrator.
	adminResult := map[string]any{
		"name":   adminInfo["username"],
		"id":     adminInfo["username"],
		"domain": "builtin",
		"roles": []any{
			map[string]any{
				"role": "admin",
			},
		},
	}

	// Add the configured administrator to the list of results.
	ret = append(ret, adminResult)

	return ret, nil
}

func (c *Client) GetUserInfoAll(cred cbauth.Creds, ctx context.Context) ([]User, error) {
	ret := make([]User, 0, 16)
	err := c.parseURLResponse("/settings/rbac/users", cred, &ret, ctx)
	if err != nil {
		return nil, err
	}
	// Set SourceType for each role based on role name
	for i := range ret {
		for j := range ret[i].Roles {
			_, sourceType := auth.RoleToAliasSource(ret[i].Roles[j].Role)
			ret[i].Roles[j].SourceType = sourceType
		}
	}
	return ret, nil
}

func rolesToParamFormat(roles []Role) string {
	var buffer bytes.Buffer
	for i, role := range roles {
		if i > 0 {
			buffer.WriteString(",")
		}
		buffer.WriteString(role.Role)
		switch role.SourceType {
		case auth.SOURCE_CATALOG:
			if role.CatalogName != "" {
				buffer.WriteString("[")
				buffer.WriteString(role.CatalogName)
				buffer.WriteString("]")
			}
		case auth.SOURCE_CREDENTIALSTORE:
			if role.CredentialId != "" {
				buffer.WriteString("[")
				buffer.WriteString(role.CredentialId)
				buffer.WriteString("]")
			}
		default: // keyspace
			if role.BucketName != "" {
				buffer.WriteString("[")
				buffer.WriteString(role.BucketName)
				if role.ScopeName != "" && role.ScopeName != "*" {
					buffer.WriteString(":")
					buffer.WriteString(role.ScopeName)
					if role.CollectionName != "" && role.CollectionName != "*" {
						buffer.WriteString(":")
						buffer.WriteString(role.CollectionName)
					}
				}
				buffer.WriteString("]")
			}
		}
	}
	return buffer.String()
}

// comma separated list of the non-empty group names
func groupsToParamFormat(groups []string) string {
	var buffer bytes.Buffer
	for _, g := range groups {
		if g == "" {
			continue
		}
		if buffer.Len() > 0 {
			buffer.WriteString(",")
		}
		buffer.WriteString(g)
	}
	return buffer.String()
}

func (c *Client) PutUserInfo(cred cbauth.Creds, u *User, ctx context.Context) error {
	params := make(map[string]any)
	if u.Name != string([]byte{0}) {
		params["name"] = u.Name
	}
	if len(u.Roles) > 0 {
		params["roles"] = rolesToParamFormat(u.Roles)
	}
	if u.Password != string([]byte{0}) {
		params["password"] = u.Password
	}
	if len(u.Groups) > 0 {
		params["groups"] = groupsToParamFormat(u.Groups)
	}
	// Without these, ns_server unlocks the user and no longer asks for a new password at the next login (MB-77037). They
	// are sent only when set: ns_server does not accept them for external users or before the cluster is fully upgraded.
	if u.Locked {
		params["locked"] = true
	}
	if u.TemporaryPassword {
		params["temporaryPassword"] = true
	}
	var target string
	switch u.Domain {
	case "external":
		target = "/settings/rbac/users/external/" + u.Id
	case "local":
		target = "/settings/rbac/users/local/" + u.Id
	default:
		return fmt.Errorf("Unknown user type: %s", u.Domain)
	}
	var ret string // PUT returns an empty string. We ignore it.
	err := c.parsePutURLResponseTerse(target, cred, params, &ret, ctx)
	return err
}

func (c *Client) GetRolesAll(cred cbauth.Creds, ctx context.Context) ([]RoleDescription, error) {
	ret := make([]RoleDescription, 0, 32)
	err := c.parseURLResponse("/settings/rbac/roles", cred, &ret, ctx)
	if err != nil {
		return nil, err
	}
	// Set SourceType for each role based on role name
	for i := range ret {
		_, sourceType := auth.RoleToAliasSource(ret[i].Role)
		ret[i].SourceType = sourceType
	}
	return ret, nil
}

func (c *Client) DeleteUser(cred cbauth.Creds, u *User, ctx context.Context) error {
	var target string
	switch u.Domain {
	case "external":
		target = "/settings/rbac/users/external/" + u.Id
	case "local":
		target = "/settings/rbac/users/local/" + u.Id
	default:
		return fmt.Errorf("Unknown user type: %s", u.Domain)
	}
	var ret string // PUT returns an empty string. We ignore it.
	err := c.parseDeleteURLResponseTerse(target, cred, nil, &ret, ctx)
	return err
}

func (c *Client) GetUserInfo(cred cbauth.Creds, u *User, ctx context.Context) error {
	var target string
	switch u.Domain {
	case "external":
		target = "/settings/rbac/users/external/" + u.Id
	case "local":
		target = "/settings/rbac/users/local/" + u.Id
	default:
		return fmt.Errorf("Unknown user type: %s", u.Domain)
	}
	err := c.parseURLResponse(target, cred, u, ctx)
	return err
}

func (c *Client) GetGroupInfo(cred cbauth.Creds, g *Group, ctx context.Context) error {
	target := fmt.Sprintf("/settings/rbac/groups/%s", g.Id)
	err := c.parseURLResponse(target, cred, g, ctx)
	return err
}

func (c *Client) PutGroupInfo(cred cbauth.Creds, g *Group, ctx context.Context) error {
	target := fmt.Sprintf("/settings/rbac/groups/%s", g.Id)
	var ret string // PUT returns an empty string. We ignore it.
	err := c.parsePutURLResponseTerse(target, cred, groupParams(g), &ret, ctx)
	return err
}

func groupParams(g *Group) map[string]any {
	params := make(map[string]any)
	if g.Desc != string([]byte{0}) {
		params["description"] = g.Desc
	}
	// without it, ns_server removes the LDAP group mapping
	if g.LdapGroupRef != "" {
		params["ldap_group_ref"] = g.LdapGroupRef
	}
	var s strings.Builder
	for i, r := range g.Roles {
		if i > 0 {
			s.WriteByte(',')
		}
		s.WriteString(r.Role)
		switch r.SourceType {
		case auth.SOURCE_CATALOG:
			if r.CatalogName != "" {
				s.WriteByte('[')
				s.WriteString(r.CatalogName)
				s.WriteByte(']')
			}
		case auth.SOURCE_CREDENTIALSTORE:
			if r.CredentialId != "" {
				s.WriteByte('[')
				s.WriteString(r.CredentialId)
				s.WriteByte(']')
			}
		default: // keyspace
			if r.BucketName != "" {
				s.WriteByte('[')
				s.WriteString(r.BucketName)
				if r.ScopeName != "" && r.ScopeName != "*" {
					s.WriteByte(':')
					s.WriteString(r.ScopeName)
					if r.CollectionName != "" && r.CollectionName != "*" {
						s.WriteByte(':')
						s.WriteString(r.CollectionName)
					}
				}
				s.WriteByte(']')
			}
		}
	}
	params["roles"] = s.String()
	return params
}

func (c *Client) DeleteGroup(cred cbauth.Creds, g *Group, ctx context.Context) error {
	target := fmt.Sprintf("/settings/rbac/groups/%s", g.Id)
	var ret string // PUT returns an empty string. We ignore it.
	err := c.parseDeleteURLResponseTerse(target, cred, nil, &ret, ctx)
	return err
}

// The subtle different between GroupInfo() and GetGroupInfoAll() is the returned maps from GroupInfo() may be missing fields
// which are always present in the Group type.
func (c *Client) GroupInfo(cred cbauth.Creds, ctx context.Context) ([]any, error) {
	ret := make([]any, 0, 1)
	err := c.parseURLResponse("/settings/rbac/groups", cred, &ret, ctx)
	if err != nil {
		return nil, err
	}
	return ret, nil
}

func (c *Client) GetGroupInfoAll(cred cbauth.Creds, ctx context.Context) ([]Group, error) {
	ret := make([]Group, 0, 16)
	err := c.parseURLResponse("/settings/rbac/groups", cred, &ret, ctx)
	if err != nil {
		return nil, err
	}
	// Set SourceType for each role based on role name
	for i := range ret {
		for j := range ret[i].Roles {
			_, sourceType := auth.RoleToAliasSource(ret[i].Roles[j].Role)
			ret[i].Roles[j].SourceType = sourceType
		}
	}
	return ret, nil
}
