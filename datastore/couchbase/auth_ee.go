//  Copyright 2017-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

//go:build enterprise

package couchbase

import (
	"fmt"

	"github.com/couchbase/query/auth"
)

func messageForDeniedPrivilege(pair auth.PrivilegePair) (string, string, string) {
	keyspace := pair.Target

	action := ""
	privilege := ""
	role := ""
	base_role := ""
	goal := "allow the statement to run"
	switch pair.Priv {
	case auth.PRIV_SREAD:
		privilege = "run data read queries on collections in the system scope"
		base_role = "admin"
		role = base_role
	case auth.PRIV_SWRITE:
		privilege = "run data write queries on collections in the system scope"
		base_role = "admin"
		role = base_role
	case auth.PRIV_READ:
		privilege = "run data read queries"
		base_role = "data_reader"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_WRITE:
		privilege = "run data write queries"
		base_role = "data_reader_writer"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_UPSERT:
		privilege = "run data upsert queries"
		base_role = "data_reader_writer"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_SYSTEM_READ:
		privilege = "run queries accessing the system tables"
		base_role = "query_system_catalog"
	case auth.PRIV_SYSTEM_WRITE:
		privilege = "run UPDATE queries on system tables"
		base_role = "query_manage_system_catalog"
	case auth.PRIV_SECURITY_WRITE:
		privilege = "run queries updating user information"
		base_role = "admin"
	case auth.PRIV_SECURITY_READ:
		privilege = "run queries accessing user information"
		base_role = "admin"
	case auth.PRIV_QUERY_SELECT:
		base_role = "query_select"
		privilege = fmt.Sprintf("run SELECT queries on %s", keyspace)
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_QUERY_UPDATE:
		base_role = "query_update"
		privilege = fmt.Sprintf("run UPDATE queries on %s", keyspace)
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_QUERY_INSERT:
		base_role = "query_insert"
		privilege = fmt.Sprintf("run INSERT queries on %s", keyspace)
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_QUERY_DELETE:
		base_role = "query_delete"
		privilege = fmt.Sprintf("run DELETE queries on %s", keyspace)
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_QUERY_BUILD_INDEX, auth.PRIV_QUERY_CREATE_INDEX,
		auth.PRIV_QUERY_ALTER_INDEX, auth.PRIV_QUERY_DROP_INDEX, auth.PRIV_QUERY_LIST_INDEX:
		privilege = "run index operations"
		base_role = "query_manage_index"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_QUERY_EXTERNAL_ACCESS:
		privilege = "run queries that send requests to external services"
		base_role = "query_external_access"
	case auth.PRIV_BACKUP_CLUSTER:
		privilege = "backup cluster metadata"
		base_role = "backup_admin"
	case auth.PRIV_BACKUP_BUCKET:
		privilege = "backup bucket metadata"
		base_role = "data_backup"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_QUERY_MANAGE_FUNCTIONS:
		privilege = "manage global functions"
		base_role = "query_manage_global_functions"
	case auth.PRIV_QUERY_EXECUTE_FUNCTIONS:
		privilege = "execute global functions"
		base_role = "query_execute_global_functions"
	case auth.PRIV_QUERY_MANAGE_SCOPE_FUNCTIONS:
		privilege = "manage scope functions"
		base_role = "query_manage_functions"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_QUERY_EXECUTE_SCOPE_FUNCTIONS:
		privilege = "execute scope functions"
		base_role = "query_execute_functions"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_QUERY_MANAGE_FUNCTIONS_EXTERNAL:
		privilege = "manage global external functions"
		base_role = "query_manage_global_external_functions"
	case auth.PRIV_QUERY_EXECUTE_FUNCTIONS_EXTERNAL:
		privilege = "execute global external functions"
		base_role = "query_execute_global_external_functions"
	case auth.PRIV_QUERY_MANAGE_SCOPE_FUNCTIONS_EXTERNAL:
		privilege = "manage scope external functions"
		base_role = "query_manage_external_functions"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_QUERY_EXECUTE_SCOPE_FUNCTIONS_EXTERNAL:
		privilege = "execute scope external functions"
		base_role = "query_execute_external_functions"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_QUERY_MANAGE_SEQUENCES:
		privilege = "manage sequences"
		base_role = "query_manage_sequences"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_QUERY_USE_SEQUENCES:
		privilege = "use sequences"
		base_role = "query_use_sequences"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_SEARCH_CREATE_INDEX, auth.PRIV_SEARCH_DROP_INDEX:
		privilege = "manage fts indices"
		base_role = "fts_admin"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_QUERY_SEQ_SCAN:
		privilege = "use sequential scans"
		base_role = "query_use_sequential_scans"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
		action = "Run the index advisor and create an appropriate index, or check that your expected index is online."
	case auth.PRIV_CLUSTER_SETTINGS_READ:
		privilege = "read system information"
		base_role = "admin"
	case auth.PRIV_CLUSTER_SETTINGS_WRITE:
		privilege = "perform system administrator operations"
		base_role = "admin"
	case auth.PRIV_USERS_READ:
		privilege = "Local User Admin"
		base_role = "user_admin_local"
	case auth.PRIV_USERS_WRITE:
		privilege = "Local User Admin"
		base_role = "user_admin_local"
	case auth.PRIV_QUERY_SCOPE_ADMIN:
		privilege = "manage scopes and collections"
		base_role = "scope_admin"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_CLUSTER_CREDENTIALSTORE_CONSUME:
		privilege = "Credential Consumer"
		base_role = "credential_consumer"
	case auth.PRIV_CREDENTIAL_WRITE:
		privilege = "manage cluster credentials"
		base_role = "credential_admin"
	case auth.PRIV_CATALOGS_READ:
		privilege = "Exteranl Catalogs Read Only Admin"
		base_role = "external_catalog_admin"
	case auth.PRIV_CATALOGS_WRITE:
		privilege = "Exteranl Catalogs Admin"
		base_role = "external_catalog_admin"
	case auth.PRIV_CATALOG_SELECT:
		privilege = fmt.Sprintf("run SELECT queries on %s Catalog", keyspace)
		base_role = "query_select_external_catalog"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_CATALOG_UPDATE:
		privilege = fmt.Sprintf("run UPDATE queries on %s Catalog", keyspace)
		base_role = "query_update_external_catalog"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_CATALOG_INSERT:
		privilege = fmt.Sprintf("run INSERT queries on %s Catalog", keyspace)
		base_role = "query_insert_external_catalog"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_CATALOG_DELETE:
		privilege = fmt.Sprintf("run DELETE queries on %s Catalog", keyspace)
		base_role = "query_delete_external_catalog"
		role = fmt.Sprintf("%s on %s", base_role, keyspace)
	case auth.PRIV_LOGS_READ:
		privilege = "read log files"
		goal = "allow access"
		base_role = "cluster_admin"
	default:
		privilege = "run this type of query"
		base_role = "admin"
	}
	if role == "" && base_role != "" {
		role = base_role
	}

	return fmt.Sprintf("User does not have credentials to %s. Add role %s to %s.", privilege, role, goal),
		base_role, action
}
