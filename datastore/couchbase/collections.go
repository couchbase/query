//  Copyright 2019-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/couchbase/cbauth"
	atomic "github.com/couchbase/go-couchbase/platform"
	memcached "github.com/couchbase/gomemcached/client" // package name is memcached
	gsi "github.com/couchbase/indexing/secondary/queryport/n1ql"
	ftsclient "github.com/couchbase/n1fty"
	"github.com/couchbase/query/aus"
	"github.com/couchbase/query/encryption"
	"github.com/couchbase/query/extparams"
	cb "github.com/couchbase/query/primitives/couchbase"
	"github.com/couchbase/query/primitives/external"
	"github.com/couchbase/query/timestamp"

	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/functions"
	functionsStorage "github.com/couchbase/query/functions/storage"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/natural/knowledge"
	"github.com/couchbase/query/sequences"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

const _DEFAULT_SCOPE_COLLECTION_NAME = "._default._default"

// ExternalCollection is an interface for external collections that provides access to external entry info
type ExternalCollection interface {
	ExternalEntry() *extparams.ExternalCollectionEntry
}

type scope struct {
	id       string
	authKey  string
	bucket   *keyspace
	cleaning int32
	uid      string

	keyspaces map[string]*collection // keyspaces by id
}

func (sc *scope) AddKeyspace(coll *collection) {
	sc.keyspaces[coll.Id()] = coll
	coll.namespace = nil
	coll.scope = sc
}

func (sc *scope) Id() string {
	return sc.id
}

func (sc *scope) Name() string {
	return sc.id
}

func (sc *scope) AuthKey() string {
	return sc.authKey
}

func (sc *scope) Uid() string {
	return sc.uid
}

func (sc *scope) BucketId() string {
	return sc.bucket.Id()
}

func (sc *scope) Bucket() datastore.Bucket {
	return sc.bucket
}

func (sc *scope) KeyspaceIds() ([]string, errors.Error) {
	ids := make([]string, len(sc.keyspaces))
	ix := 0
	for k := range sc.keyspaces {
		ids[ix] = k
		ix++
	}
	return ids, nil
}

func (sc *scope) KeyspaceNames() ([]string, errors.Error) {
	ids := make([]string, len(sc.keyspaces))
	ix := 0
	for _, v := range sc.keyspaces {
		ids[ix] = v.Name()
		ix++
	}
	return ids, nil
}

func (sc *scope) objectFullName(id string) string {
	return fullName(sc.bucket.namespace.name, sc.bucket.name, sc.id, id)
}

func (sc *scope) KeyspaceById(id string) (datastore.Keyspace, errors.Error) {
	ks := sc.keyspaces[id]
	if ks == nil {
		return nil, errors.NewCbKeyspaceNotFoundError(nil, sc.objectFullName(id))
	}
	return ks, nil
}

func (sc *scope) KeyspaceByName(name string) (datastore.Keyspace, errors.Error) {
	for _, v := range sc.keyspaces {
		if v != nil && name == v.Name() {
			return v, nil
		}
	}
	return nil, errors.NewCbKeyspaceNotFoundError(nil, sc.objectFullName(name))
}

const _CREATE_COLLECTION_MAXTTL = "maxTTL"

var _CREATE_COLLECTION_OPTIONS = []string{_CREATE_COLLECTION_MAXTTL}

func (sc *scope) CreateCollection(context datastore.QueryContext, name, catalog, credential string, with value.Value) errors.Error {
	var params map[string]interface{}

	if with != nil {
		if catalog != "" {
			params, _ = with.Actual().(map[string]interface{})
		} else {
			// Regular collection - validate regular WITH options and put maxTTL into params
			err := validateWithOptions(with, _CREATE_COLLECTION_OPTIONS)
			if err != nil {
				return errors.NewCbBucketCreateCollectionError(sc.objectFullName(name), err)
			}
			maxTTL, _, err := getIntWithOption(with, _CREATE_COLLECTION_MAXTTL, false)
			if err != nil {
				return errors.NewCbBucketCreateCollectionError(sc.objectFullName(name), err)
			}
			if maxTTL != 0 {
				params = map[string]interface{}{_CREATE_COLLECTION_MAXTTL: maxTTL}
			}
		}
	}

	ctx, cancel := reqContext(context)
	defer cancel()
	err := sc.bucket.cbbucket.CreateCollection(context.Credential(), sc.id, name, catalog, credential, params, ctx)
	if err != nil {
		return errors.NewCbBucketCreateCollectionError(sc.objectFullName(name), err)
	}
	if catalog == "" {
		sc.bucket.setNeedsManifest()
	}
	return nil
}

func (sc *scope) AlterCollection(context datastore.QueryContext, name string, with value.Value) errors.Error {
	var params map[string]any
	if with != nil {
		bytes, err := with.MarshalJSON()
		if err == nil {
			json.Unmarshal(bytes, &params)
		}
	}
	ctx, cancel := reqContext(context)
	defer cancel()
	cbErr := sc.bucket.cbbucket.AlterCollection(context.Credential(), sc.id, name, params, ctx)
	if cbErr != nil {
		return errors.NewCbBucketAlterCollectionError(sc.objectFullName(name), cbErr)
	}
	return nil
}

func (sc *scope) DropCollection(context datastore.QueryContext, name string) errors.Error {
	ctx, cancel := reqContext(context)
	defer cancel()
	err := sc.bucket.cbbucket.DropCollection(context.Credential(), sc.id, name, ctx)
	if err != nil {
		return errors.NewCbBucketDropCollectionError(sc.objectFullName(name), err)
	}
	sc.bucket.setNeedsManifest()
	return nil
}

func (sc *scope) DropAllSequences(cacheOnly bool) errors.Error {
	return sequences.DropAllSequences(sc.bucket.namespace.name, sc.bucket.name, sc.id, sc.uid, cacheOnly)
}

type collection struct {
	sync.Mutex
	id               string
	name             string
	uid              uint32
	uidString        string
	namespace        *namespace
	scope            *scope
	bucket           *keyspace
	fullName         string
	authKey          string
	checked          bool
	gsiIndexer       datastore.Indexer
	gsiIndexerClosed datastore.Indexer
	ftsIndexer       datastore.Indexer
	ftsIndexerClosed datastore.Indexer
	ssIndexer        datastore.Indexer
	chkIndex         chkIndexDict
	isDefault        bool
	isBucket         bool
	maxTTL           int64
	isSystem         bool
	isExternal       bool
	externalEntry    *extparams.ExternalCollectionEntry
}

func getUser(context datastore.QueryContext) string {
	if _SKIP_IMPERSONATE {
		return ""
	}
	creds := context.Credentials()
	if creds == nil {
		return ""
	}
	userList := creds.CbauthCredentialsList
	if userList == nil {
		return ""
	}
	d := userList[0].Domain()
	if d == "local" || d == "builtin" {
		return userList[0].Name()
	}

	// KV format for LDAP users is "^user"
	return "^" + userList[0].Name()
}

func (coll *collection) Id() string {
	return coll.id
}

func (coll *collection) Name() string {
	return coll.name
}

func (coll *collection) QualifiedName() string {
	if coll.isBucket {
		return coll.fullName + _DEFAULT_SCOPE_COLLECTION_NAME
	}
	return coll.fullName
}

func (coll *collection) AuthKey() string {
	return coll.authKey
}

func (coll *collection) Uid() string {
	return coll.uidString
}

func (coll *collection) NamespaceId() string {
	if coll.namespace == nil {
		return ""
	}
	return coll.namespace.Id()
}

func (coll *collection) Namespace() datastore.Namespace {
	return coll.namespace
}

func (coll *collection) ScopeId() string {
	if coll.scope == nil {
		return ""
	}
	return coll.scope.Id()
}

func (coll *collection) Scope() datastore.Scope {
	return coll.scope
}

func (coll *collection) MaxTTL() int64 {
	return coll.maxTTL
}

func (coll *collection) Stats(context datastore.QueryContext, which []datastore.KeyspaceStats) ([]int64, errors.Error) {
	return coll.bucket.stats(context, which, &memcached.ClientContext{CollId: coll.uid, User: getUser(context)})
}

func (coll *collection) Count(context datastore.QueryContext) (int64, errors.Error) {
	return coll.bucket.count(context, &memcached.ClientContext{CollId: coll.uid, User: getUser(context)})
}

func (coll *collection) Size(context datastore.QueryContext) (int64, errors.Error) {
	return coll.bucket.size(context, &memcached.ClientContext{CollId: coll.uid, User: getUser(context)})
}

func (coll *collection) Indexer(name datastore.IndexType) (datastore.Indexer, errors.Error) {

	// external collections don't have indexers
	if coll.isExternal {
		return nil, nil
	}

	// default collection
	if coll.isDefault {
		k := datastore.Keyspace(coll.bucket)
		return k.Indexer(name)
	}

	coll.loadIndexes()
	switch name {
	case datastore.GSI, datastore.DEFAULT:
		if coll.gsiIndexer != nil {
			waitForIndexerSync(coll.gsiIndexer)
			return coll.gsiIndexer, nil
		}
		return nil, errors.NewCbIndexerNotImplementedError(nil, fmt.Sprintf("GSI may not be enabled"))
	case datastore.FTS:
		if coll.ftsIndexer != nil {
			return coll.ftsIndexer, nil
		}
		return nil, errors.NewCbIndexerNotImplementedError(nil, fmt.Sprintf("FTS may not be enabled"))
	case datastore.SEQ_SCAN:
		if coll.ssIndexer != nil {
			return coll.ssIndexer, nil
		}
		return nil, errors.NewCbIndexerNotImplementedError(nil, fmt.Sprintf("Sequential scans may not be enabled"))
	default:
		return nil, errors.NewCbIndexerNotImplementedError(nil, fmt.Sprintf("Type %s", name))
	}
}

func (coll *collection) Indexers() ([]datastore.Indexer, errors.Error) {
	var err errors.Error

	// external collections don't have indexers
	if coll.isExternal {
		return nil, nil
	}

	// default collection
	if coll.isDefault {
		k := datastore.Keyspace(coll.bucket)
		return k.Indexers()
	}

	coll.loadIndexes()
	indexers := make([]datastore.Indexer, 0, 2)

	if coll.gsiIndexer != nil {
		indexers = append(indexers, coll.gsiIndexer)
		err = checkIndexCache(coll.QualifiedName(), coll.gsiIndexer, &coll.chkIndex)
	}
	if coll.ftsIndexer != nil {
		indexers = append(indexers, coll.ftsIndexer)
	}
	if coll.ssIndexer != nil {
		indexers = append(indexers, coll.ssIndexer)
	}
	return indexers, err
}

func (coll *collection) loadIndexes() {
	var qerr errors.Error

	if coll.checked {
		return
	}
	coll.Lock()
	defer coll.Unlock()

	// somebody may have already done it while we were waiting
	if coll.checked {
		return
	}

	namespace := coll.namespace
	store := namespace.store
	connSecConfig := store.connSecConfig
	coll.gsiIndexer, qerr = gsi.NewGSIIndexer2(store.URL(), namespace.name, coll.bucket.name, coll.scope.id, coll.id, connSecConfig)
	if qerr != nil {
		coll.gsiIndexer = nil
		logging.Warnf("Error loading GSI indexes for keyspace %s. Error %v", coll.id, qerr)
	} else {
		coll.gsiIndexer.SetConnectionSecurityConfig(connSecConfig)
	}

	// FTS indexer
	coll.ftsIndexer, qerr = ftsclient.NewFTSIndexer2(store.URL(), namespace.name, coll.bucket.name, coll.scope.id, coll.id)
	if qerr != nil {
		logging.Warnf("Error loading FTS indexes for keyspace %s. Error %v", coll.id, qerr)
	} else {
		coll.ftsIndexer.SetConnectionSecurityConfig(connSecConfig)
	}

	if coll.bucket.cbbucket.HasCapability(cb.RANGE_SCAN) {
		coll.ssIndexer = newSeqScanIndexer(coll)
		coll.ssIndexer.SetConnectionSecurityConfig(connSecConfig)
	} else {
		coll.ssIndexer = nil
	}

	coll.checked = true
}

func (coll *collection) GetRandomEntry(xattrs bool, context datastore.QueryContext) (string, value.Value, errors.Error) {
	return coll.bucket.getRandomEntry(context, coll.scope.id, coll.id, xattrs,
		&memcached.ClientContext{CollId: coll.uid, User: getUser(context)})
}

func (coll *collection) Fetch(keys []string, fetchMap map[string]value.AnnotatedValue, context datastore.QueryContext,
	subPaths []string, projection []string, useSubDoc bool) errors.Errors {

	return coll.bucket.fetch(coll.fullName, coll.QualifiedName(), coll.scope.id, coll.id, keys, fetchMap, context, subPaths,
		projection, useSubDoc, &memcached.ClientContext{CollId: coll.uid, User: getUser(context)})
}

func (coll *collection) Insert(inserts value.Pairs, context datastore.QueryContext, preserveMutations bool) (int,
	value.Pairs, errors.Errors) {

	return coll.bucket.performOp(MOP_INSERT, coll.QualifiedName(), coll.scope.id, coll.id,
		inserts, preserveMutations, context, &memcached.ClientContext{CollId: coll.uid, User: getUser(context)})
}

func (coll *collection) Update(updates value.Pairs, context datastore.QueryContext, preserveMutations bool) (int,
	value.Pairs, errors.Errors) {

	return coll.bucket.performOp(MOP_UPDATE, coll.QualifiedName(), coll.scope.id, coll.id,
		updates, preserveMutations, context, &memcached.ClientContext{CollId: coll.uid, User: getUser(context)})
}

func (coll *collection) Upsert(upserts value.Pairs, context datastore.QueryContext, preserveMutations bool) (int,
	value.Pairs, errors.Errors) {

	return coll.bucket.performOp(MOP_UPSERT, coll.QualifiedName(), coll.scope.id, coll.id,
		upserts, preserveMutations, context, &memcached.ClientContext{CollId: coll.uid, User: getUser(context)})
}

func (coll *collection) Delete(deletes value.Pairs, context datastore.QueryContext, preserveMutations bool) (int,
	value.Pairs, errors.Errors) {

	return coll.bucket.performOp(MOP_DELETE, coll.QualifiedName(), coll.scope.id, coll.id,
		deletes, preserveMutations, context, &memcached.ClientContext{CollId: coll.uid, User: getUser(context)})
}

func (coll *collection) SetSubDoc(key string, elems value.Pairs, context datastore.QueryContext) (
	value.Pairs, errors.Error) {

	cc := &memcached.ClientContext{CollId: coll.uid, User: getUser(context)}
	err := setMutateClientContext(context, cc)
	if err != nil {
		return nil, err
	}
	ops := make([]memcached.SubDocOp, len(elems))
	for i := range elems {
		ops[i].Path = elems[i].Name
		b, e := json.Marshal(elems[i].Value)
		if e != nil {
			return nil, errors.NewSubDocSetError(e)
		}
		ops[i].Value = b
		ops[i].Counter = (elems[i].Options != nil && elems[i].Options.Truth())
	}
	mcr, e := coll.bucket.cbbucket.SetsSubDoc(key, ops, cc)
	if e != nil {
		if isNotFoundError(e) {
			return nil, errors.NewKeyNotFoundError(key, "", nil)
		}
		return nil, errors.NewSubDocSetError(e)
	}
	return processSubDocResults(ops, mcr), nil
}

func (coll *collection) Release(bclose bool) {
	if coll.gsiIndexer != coll.gsiIndexerClosed {
		if gsiIndexer, ok := coll.gsiIndexer.(interface{ Close() }); ok {
			gsiIndexer.Close()
		}
		coll.gsiIndexerClosed = coll.gsiIndexer
	}
	// close an ftsIndexer that belongs to this keyspace
	if coll.ftsIndexer != coll.ftsIndexerClosed {
		if ftsIndexerCloser, ok := coll.ftsIndexer.(io.Closer); ok {
			// FTSIndexer implements a Close() method
			ftsIndexerCloser.Close()
		}
		coll.ftsIndexerClosed = coll.ftsIndexer
	}
}

func (coll *collection) Flush(context datastore.QueryContext) errors.Error {
	ctx, cancel := reqContext(context)
	defer cancel()
	err := coll.bucket.cbbucket.FlushCollection(context.Credential(), coll.scope.id, coll.id, ctx)
	if err != nil {
		return errors.NewCbBucketFlushCollectionError(coll.scope.objectFullName(coll.id), err)
	}
	return nil
}

func (coll *collection) IsBucket() bool {
	return coll.isBucket
}

func (coll *collection) IsSystemCollection() bool {
	return coll.isSystem
}

func (coll *collection) IsExternalCollection() bool {
	return coll.isExternal
}

// credentialAllowlist builds an allowlist map from a credential's URLWhitelist guardrail.
// Returns nil when the credential is nil or carries no URLWhitelist, which causes
// ValidateURLInAllowlist to skip this allowlist entry entirely.
func credentialAllowlist(cred *cbauth.Credential) map[string]interface{} {
	if cred == nil {
		return nil
	}
	wl := cred.Meta.Guardrails.URLWhitelist
	if wl == nil {
		return nil
	}
	return map[string]interface{}{
		util.AllowlistKeyAllAccess:      wl.AllAccess,
		util.AllowlistKeyAllowedURLs:    wl.AllowedURLs,
		util.AllowlistKeyDisallowedURLs: wl.DisallowedURLs,
	}
}

func (coll *collection) ExternalScan(params *datastore.ExternalScanParams, queryContext datastore.QueryContext,
	conn *datastore.IndexConnection) {
	defer conn.Sender().Close()
	params.ErrTemplate["name"] = coll.fullName
	if !coll.isExternal {
		conn.Fatal(errors.NewDatastoreExternalCollectionError(nil,
			"ExternalScan called on non-external collection", params.ErrTemplate))
		return
	}

	var externalEntry *extparams.ExternalCollectionEntry
	var catalogInfo *extparams.CatalogEntry

	if params.ExternalEntry == nil {
		externalEntry = coll.externalEntry
		if externalEntry == nil {
			conn.Fatal(errors.NewDatastoreExternalCollectionError(nil,
				"External collection metadata not found", params.ErrTemplate))
			return
		}
		catalogInfo = externalEntry.CatalogInfo
		if catalogInfo == nil {
			coll.bucket.namespace.nslock.RLock()
			catalogInfo = coll.bucket.namespace.externalCatalogs[externalEntry.Catalog]
			coll.bucket.namespace.nslock.RUnlock()
		}
		if catalogInfo == nil {
			conn.Fatal(errors.NewDatastoreExternalCollectionError(nil,
				"Catalog information not found for external collection", params.ErrTemplate))
			return
		}
		params.ErrTemplate["catalogType"] = catalogInfo.CatalogType
		params.ErrTemplate["catalogCredId"] = catalogInfo.CredentialId
		params.ErrTemplate["collCredId"] = externalEntry.CredentialId

		if catalogInfo.CredentialId != "" {
			cred, credErr := queryContext.ExternalCredential(catalogInfo.CredentialId)
			if credErr != nil {
				conn.Fatal(errors.NewDatastoreExternalCollectionError(nil,
					fmt.Sprintf("Catalog Credential error :%v", credErr), params.ErrTemplate))
				return
			}
			params.CatalogCred = cred
			if catalogInfo.URI != "" {
				u, err := util.CheckURLInAllowlist(catalogInfo.URI, nil, credentialAllowlist(params.CatalogCred))
				if err != nil {
					conn.Fatal(errors.NewDatastoreExternalCollectionError(nil,
						fmt.Sprintf("Catalog URI not permitted: %v", err), params.ErrTemplate))
					return
				}
				// the scan uses the URI in the form it was checked in
				params.CatalogURI = u.String()
			}
		}
		if externalEntry.CredentialId != "" && externalEntry.CredentialId == catalogInfo.CredentialId {
			params.CollectionCred = params.CatalogCred
		} else {
			cred, credErr := queryContext.ExternalCredential(externalEntry.CredentialId)
			if credErr != nil {
				conn.Fatal(errors.NewDatastoreExternalCollectionError(nil,
					fmt.Sprintf("Collection Credential error :%v", credErr), params.ErrTemplate))
				return
			}
			params.CollectionCred = cred
		}
		params.ExternalEntry = externalEntry
	} else {
		externalEntry = params.ExternalEntry.(*extparams.ExternalCollectionEntry)
		catalogInfo = externalEntry.CatalogInfo
		if catalogInfo == nil {
			coll.bucket.namespace.nslock.RLock()
			catalogInfo = coll.bucket.namespace.externalCatalogs[externalEntry.Catalog]
			coll.bucket.namespace.nslock.RUnlock()
		}
	}

	switch catalogInfo.CatalogType {
	case extparams.CatalogTypeIceberg:
		if err := external.ScanIcebergCatalog(externalEntry, params, queryContext, conn); err != nil {
			conn.Fatal(err)
		}
	default:
		conn.Fatal(errors.NewDatastoreExternalCollectionError(nil,
			fmt.Sprintf("Catalog type '%s' is not supported for external scan", catalogInfo.CatalogType),
			params.ErrTemplate))
	}
}

func (coll *collection) ExternalEntry() *extparams.ExternalCollectionEntry {
	return coll.externalEntry
}

func (coll *collection) StartKeyScan(context datastore.QueryContext, ranges []*datastore.SeqScanRange,
	offset int64, limit int64, ordered bool, timeout time.Duration, pipelineSize int, serverless bool,
	skipKey func(string) bool, cons datastore.ScanConsistency, vector timestamp.Vector) (
	interface{}, errors.Error) {

	r := make([]*cb.SeqScanRange, len(ranges))
	for i := range ranges {
		r[i] = &cb.SeqScanRange{}
		r[i].Init(ranges[i].Start, ranges[i].ExcludeStart, ranges[i].End, ranges[i].ExcludeEnd)
	}

	encryptionKey, err := context.GetActiveEncryptionKey(encryption.KeyDataType{TypeName: encryption.BUCKET_KEY_DATATYPE,
		BucketUUID: coll.bucket.Uid()})
	if err != nil {
		return nil, err
	}

	snapshotReqs, err := buildSnapshotReqs(cons, vector, timeout, coll.uid, coll.bucket.cbbucket)
	if err != nil {
		return nil, err
	}

	return coll.bucket.cbbucket.StartKeyScan(context.RequestId(), context, coll.uid, "", "", r, offset, limit, ordered, timeout,
		pipelineSize, serverless, context.UseReplica(), skipKey, encryptionKey, snapshotReqs)
}

func (coll *collection) StopScan(scan interface{}) (uint64, errors.Error) {
	return coll.bucket.cbbucket.StopScan(scan)
}

func (coll *collection) FetchKeys(scan interface{}, timeout time.Duration) ([]string, errors.Error, bool) {
	return coll.bucket.cbbucket.FetchKeys(scan, timeout)
}

func (coll *collection) FetchDocs(scan interface{}, timeout time.Duration) ([]value.AnnotatedValue, errors.Error, bool) {
	return coll.bucket.cbbucket.FetchDocs(scan, timeout)
}

func (coll *collection) StartRandomScan(context datastore.QueryContext, sampleSize int, timeout time.Duration,
	pipelineSize int, serverless bool, xattrs bool, withDocs bool) (interface{}, errors.Error) {
	encryptionKey, err := context.GetActiveEncryptionKey(encryption.KeyDataType{TypeName: encryption.BUCKET_KEY_DATATYPE,
		BucketUUID: coll.bucket.Uid()})
	if err != nil {
		return nil, err
	}

	return coll.bucket.cbbucket.StartRandomScan(context.RequestId(), context, coll.uid, "", "", sampleSize, timeout, pipelineSize,
		serverless, context.UseReplica(), xattrs, withDocs, encryptionKey)
}

func buildScopesAndCollections(mani *cb.Manifest, externalMani *cb.ExternalManifest,
	bucket *keyspace) (map[string]*scope, datastore.Keyspace) {
	bucket.namespace.nslock.RLock()
	catalogs := bucket.namespace.externalCatalogs
	bucket.namespace.nslock.RUnlock()
	scopes := make(map[string]*scope, len(mani.Scopes))
	var defaultCollection *collection

	for _, s := range mani.Scopes {
		scope := &scope{
			id:        s.Name,
			bucket:    bucket,
			keyspaces: make(map[string]*collection, len(s.Collections)),
			authKey:   bucket.name + ":" + s.Name,
			uid:       fmt.Sprintf("%08x", s.Uid),
		}
		for _, c := range s.Collections {
			coll := &collection{
				id:        c.Name,
				name:      c.Name,
				namespace: bucket.namespace,
				fullName:  bucket.namespace.name + ":" + bucket.name + "." + s.Name + "." + c.Name,
				uid:       uint32(c.Uid),
				uidString: strconv.FormatUint(c.Uid, 16),
				scope:     scope,
				maxTTL:    c.MaxTTL,
			}
			scope.keyspaces[c.Name] = coll
			coll.bucket = bucket
			if s.Uid == 0 && c.Uid == 0 {
				coll.isDefault = true

				// the authorization key for the default collection is the bucket
				coll.authKey = bucket.name

				// the default collection has the bucket name to represent itself as the bucket
				// this is to differentiate from the default collection being addressed explicitly
				defaultCollection = &collection{
					id:        c.Name,
					name:      bucket.name,
					namespace: bucket.namespace,
					fullName:  bucket.namespace.name + ":" + bucket.name,
					authKey:   bucket.name,
					uid:       uint32(c.Uid),
					uidString: strconv.FormatUint(c.Uid, 16),
					scope:     scope,
					bucket:    bucket,
					isDefault: true,
					isBucket:  true,
					maxTTL:    c.MaxTTL,
				}
			} else {
				coll.authKey = bucket.name + ":" + scope.id + ":" + coll.name
				coll.isSystem = scope.id == _BUCKET_SYSTEM_SCOPE && coll.id == _BUCKET_SYSTEM_COLLECTION
			}
		}

		if externalMani != nil {
			if extCollections, eok := externalMani.Scopes[s.Name]; eok {
				for _, ec := range extCollections.Collections {
					ecCopy := *ec
					ecCopy.CatalogInfo = catalogs[ec.Catalog]
					coll := &collection{
						id:            ec.Collection,
						name:          ec.Collection,
						namespace:     bucket.namespace,
						fullName:      bucket.namespace.name + ":" + bucket.name + "." + s.Name + "." + ec.Collection,
						scope:         scope,
						bucket:        bucket,
						authKey:       bucket.name + ":" + scope.id + ":" + ec.Collection,
						isExternal:    true,
						externalEntry: &ecCopy,
					}
					scope.keyspaces[ec.Collection] = coll
				}
			}
		}

		scopes[s.Name] = scope
	}
	return scopes, defaultCollection
}

func refreshScopesAndCollections(mani *cb.Manifest, externalMani *cb.ExternalManifest,
	bucket *keyspace) (map[string]*scope, datastore.Keyspace) {
	oldScopes := bucket.scopes

	// this shouldn't happen on a refresh, but if there aren't old scopes, just go
	if oldScopes == nil {
		return nil, nil
	}

	bucket.namespace.nslock.RLock()
	catalogs := bucket.namespace.externalCatalogs
	bucket.namespace.nslock.RUnlock()

	scopes := make(map[string]*scope, len(mani.Scopes))
	var defaultCollection *collection

	// check the new scopes
	for _, s := range mani.Scopes {
		scope := &scope{
			id:        s.Name,
			bucket:    bucket,
			keyspaces: make(map[string]*collection, len(s.Collections)),
			authKey:   bucket.name + ":" + s.Name,
			uid:       fmt.Sprintf("%08x", s.Uid),
		}

		oldScope := oldScopes[s.Name]

		// MB-76326: a scope that was dropped and recreated with the same name since the last
		// refresh has a new UID: clear the old one, and treat this one as new
		if oldScope != nil && oldScope.Uid() != scope.uid {
			clearRecreatedScope(bucket, oldScope)
			oldScope = nil
		}

		var copiedIndexers map[string]bool
		if oldScope != nil {
			copiedIndexers = make(map[string]bool, len(oldScope.keyspaces))
		} else {
			copiedIndexers = nil
		}
		for _, c := range s.Collections {
			coll := &collection{
				id:        c.Name,
				name:      c.Name,
				namespace: bucket.namespace,
				fullName:  bucket.namespace.name + ":" + bucket.name + "." + s.Name + "." + c.Name,
				uid:       uint32(c.Uid),
				uidString: strconv.FormatUint(c.Uid, 16),
				scope:     scope,
				maxTTL:    c.MaxTTL,
			}
			scope.keyspaces[c.Name] = coll
			coll.bucket = bucket

			// copy the indexers
			if oldScope != nil {
				oldColl := oldScope.keyspaces[c.Name]
				if oldColl != nil && oldColl.Uid() == coll.Uid() {
					oldColl.Lock()
					coll.gsiIndexer = oldColl.gsiIndexer
					coll.ftsIndexer = oldColl.ftsIndexer
					coll.ssIndexer = oldColl.ssIndexer
					coll.checked = oldColl.checked
					copiedIndexers[c.Name] = true
					oldColl.Unlock()
				}
			}
			if s.Uid == 0 && c.Uid == 0 {
				coll.isDefault = true
				coll.authKey = bucket.name

				// the default collection has the bucket name to represent itself as the bucket
				// this is to differentiate from the default collection being addressed explicitly
				defaultCollection = &collection{
					id:        c.Name,
					name:      bucket.name,
					namespace: bucket.namespace,
					fullName:  bucket.namespace.name + ":" + bucket.name,
					authKey:   bucket.name,
					uid:       uint32(c.Uid),
					uidString: strconv.FormatUint(c.Uid, 16),
					scope:     scope,
					bucket:    bucket,
					isDefault: true,
					isBucket:  true,
					maxTTL:    c.MaxTTL,
				}

				// copy the indexers
				if bucket.defaultCollection != nil {
					switch old := bucket.defaultCollection.(type) {
					case *collection:
						old.Lock()
						coll.gsiIndexer = old.gsiIndexer
						coll.ftsIndexer = old.ftsIndexer
						coll.ssIndexer = old.ssIndexer
						coll.checked = old.checked
						old.Unlock()
					case *keyspace:
						old.Lock()
						coll.gsiIndexer = old.gsiIndexer
						coll.ftsIndexer = old.ftsIndexer
						coll.ssIndexer = old.ssIndexer
						coll.checked = old.indexersLoaded
						old.Unlock()
					}
				}
			} else {
				coll.authKey = bucket.name + ":" + scope.id + ":" + coll.name
				coll.isSystem = scope.id == _BUCKET_SYSTEM_SCOPE && coll.id == _BUCKET_SYSTEM_COLLECTION
			}
		}

		if externalMani != nil {
			if extCollections, eok := externalMani.Scopes[s.Name]; eok {
				for _, ec := range extCollections.Collections {
					ecCopy := *ec
					ecCopy.CatalogInfo = catalogs[ec.Catalog]
					coll := &collection{
						id:            ec.Collection,
						name:          ec.Collection,
						namespace:     bucket.namespace,
						fullName:      bucket.namespace.name + ":" + bucket.name + "." + s.Name + "." + ec.Collection,
						scope:         scope,
						bucket:        bucket,
						authKey:       bucket.name + ":" + scope.id + ":" + ec.Collection,
						isExternal:    true,
						externalEntry: &ecCopy,
					}
					scope.keyspaces[ec.Collection] = coll
				}
			}
		}

		scopes[s.Name] = scope

		// clear collections that have disappeared
		if oldScope != nil {
			checked := false
			for n, c := range oldScope.keyspaces {
				if scope.keyspaces[n] == nil {
					if !checked {
						checked = true
						// MB-43070 only have one stat cleaner
						if atomic.AddInt32(&oldScope.cleaning, 1) != 1 {
							break
						}
					}

					// once CBO stats migration has started (i.e. not in waiting
					// mode), some node in the cluster may be migrating (or have
					// migrated) its CBO stats, so calling DropDictionaryEntry()
					// here could either deadlock on migration status or race with
					// an in-flight migration on another node and delete a CBO stats
					// entry out from under it (MB-73270) - skip and wait till
					// next time cleanup happens. If CBO stats migration is still
					// in waiting mode (mixed-mode cluster) it should be safe to
					// clean up directly
					if isCBOStatsMigrationWaiting() || !isMigratingCBOStats() {
						DropDictionaryEntry(oldScope.keyspaces[n].QualifiedName(), oldScope.Uid(), false, true)
					}
					if kerr := knowledge.DropCollection(bucket.namespace.name, bucket.name, oldScope.Name(), oldScope.Uid(),
						c.Name(), c.Uid()); kerr != nil {
						logging.Warnf("Error dropping knowledge for collection %s.%s.%s: %v",
							bucket.name, oldScope.Name(), c.Name(), kerr)
					}
					aus.DropCollection(bucket.namespace.name, bucket.name, oldScope.Name(), oldScope.Uid(),
						c.Name(), c.Uid())
				}
			}

			// always check for releasing indexers
			for n, _ := range oldScope.keyspaces {
				if _, copied := copiedIndexers[n]; !copied && oldScope.keyspaces[n] != nil {
					oldScope.keyspaces[n].Release(false)
				}
			}
		}
	}

	// Clear scopes that have disappeared
	for n, _ := range oldScopes {

		// not here anymore
		if scopes[n] == nil {
			clearOldScope(bucket, oldScopes[n], false, true)
		}
	}

	return scopes, defaultCollection
}

// A scope dropped and recreated with the same name between two manifest refreshes is seen here
// only as a change of UID (MB-76326). The old scope's entries can be told apart from the new
// one's only where they are keyed by scope UID: CBO stats, UDFs and sequences in the bucket's
// _system collection. Before migration completes (e.g. in a mixed-version cluster), CBO stats in
// N1QL_SYSTEM_BUCKET and UDFs in metakv are keyed by scope name only, and the new scope may
// already have its own there, created on another node: clean up as for a dropped scope only once
// both have migrated. Otherwise just clear this node's caches and release the old collections'
// indexers; entries left in _system are removed by CleanupSystemCollection, which also matches the
// scope UID, when the bucket is next loaded. isMigratingCBOStats() and IsMigratingUDF() don't
// block, unlike UseSystemStorage().
func clearRecreatedScope(bucket *keyspace, s *scope) {
	if !isMigratingCBOStats() && !functionsStorage.IsMigratingUDF() {
		clearOldScope(bucket, s, false, true)
		return
	}

	// MB-43070 only have one stat cleaner
	if atomic.AddInt32(&s.cleaning, 1) != 1 {
		return
	}
	names := make([]string, 0, len(s.keyspaces))
	for _, val := range s.keyspaces {
		if val != nil {
			names = append(names, val.QualifiedName())
			val.Release(false)
		}
	}
	functions.ClearScopeEntries(bucket.namespace.name, bucket.name, s.Name())
	s.DropAllSequences(true)

	// DropDictCacheEntry() can wait for CBO stats migration: as in DropDictionaryEntry(), don't
	// wait with the bucket locked (MB-43070)
	go func() {
		for _, name := range names {
			DropDictCacheEntry(name, false)
		}
	}()
}

func dropDictCacheEntries(bucket *keyspace) {
	cleanUp := true
	for n, s := range bucket.scopes {
		bucket.scopes[n] = nil
		cleanUp = clearOldScope(bucket, s, true, cleanUp)
	}
}

func clearOldScope(bucket *keyspace, s *scope, isDropBucket bool, cleanUp bool) bool {

	// MB-43070 only have one stat cleaner
	if atomic.AddInt32(&s.cleaning, 1) != 1 {
		return cleanUp
	}

	// once CBO stats migration has started (i.e. not in waiting mode), some node in the cluster
	// may be migrating (or have migrated) its CBO stats, so calling DropDictionaryEntry() here
	// could either deadlock on migration status or race with an in-flight migration on
	// another node and delete a CBO stats entry out from under it (MB-73270) - skip and wait till
	// next time cleanup happens. If CBO stats migration is still in waiting mode (mixed-mode cluster)
	// it should be safe to clean up directly
	if isCBOStatsMigrationWaiting() || !isMigratingCBOStats() {
		// do not modify s.keyspaces since it may be concurrently used by other callers of
		// refreshScopesAndCollections whilst this clean-up is still taking place
		for _, val := range s.keyspaces {
			if val != nil {
				DropDictionaryEntry(val.QualifiedName(), s.Uid(), isDropBucket, true)
				// invoke Release(..) on collection for any cleanup
				val.Release(false)
			}
		}
	}

	// once UDF migration has started (i.e. not in waiting mode), some node in the cluster
	// may be migrating (or have migrated) its UDFs, so calling functionsStorage.DropScope() here
	// could either deadlock on migration status or race with an in-flight migration on
	// another node and delete a function out from under it (MB-73270) - skip and wait till
	// next time cleanup happens. If UDF migration is still in waiting mode (mixed-mode cluster)
	// it should be safe to clean up directly
	//
	// as with the dictionary entries above, when the whole bucket is being dropped there is nothing
	// to remove from its _system collection - it is going away too - so restrict these to this
	// node's caches (MB-73823). Scanning it live would at best fail (this path runs from
	// KeyspaceDeleteCallback, i.e. after the bucket has already gone) and at worst resolve a
	// same-named bucket recreated in the interim and delete its live data, since none of these
	// storage keys carry the bucket name and scope UIDs restart per bucket. Anything genuinely
	// orphaned is reclaimed by CleanupSystemCollection when the bucket is next loaded
	if cleanUp && (functionsStorage.IsUDFMigrationWaiting() || !functionsStorage.IsMigratingUDF()) {
		if err := s.DropAllSequences(isDropBucket); err == nil || err.Code() != errors.E_CB_KEYSPACE_NOT_FOUND {
			// note this still cleans up metakv-stored UDFs on a bucket drop: those live outside
			// the bucket and nothing else removes them
			functionsStorage.DropScope(bucket.namespace.name, bucket.name, s.Name(), s.Uid(), isDropBucket)
			if !isDropBucket {
				// AUS keeps no local cache, so there is nothing to do here on a bucket drop
				aus.DropScope(bucket.namespace.name, bucket.name, s.Name(), s.Uid())
			}
			if kerr := knowledge.DropScope(bucket.namespace.name, bucket.name, s.Name(), s.Uid(),
				isDropBucket); kerr != nil {
				logging.Warnf("Error dropping knowledge for scope %s.%s: %v", bucket.name, s.Name(), kerr)
			}
			return true
		}
	}
	return false
}

func clearDictCacheEntries(bucket *keyspace) {
	for i, s := range bucket.scopes {
		bucket.scopes[i] = nil
		for j, val := range s.keyspaces {
			if val != nil {
				s.keyspaces[j] = nil
				DropDictCacheEntry(val.QualifiedName(), false)
				// invoke Release(..) on collection for any cleanup
				val.Release(false)
			}
		}
		functions.ClearScopeEntries(bucket.namespace.name, bucket.name, s.Name())
	}
}

func validateWithOptions(with value.Value, valid []string) error {
	for k, _ := range with.Fields() {
		found := false
		for _, v := range valid {
			if k == v {
				found = true
				break
			}
		}
		if !found {
			return errors.NewWithInvalidOptionError(k)
		}
	}
	return nil
}

func getIntWithOption(with value.Value, opt string, optional bool) (int64, bool, error) {
	v, found := with.Field(opt)
	if !found || v.Type() != value.NUMBER {
		if !found && optional {
			return 0, false, nil
		}
		return 0, true, errors.NewWithInvalidValueError(opt, "Integer expected")
	}
	i, ok := value.IsIntValue(v)
	if !ok {
		return 0, true, errors.NewWithInvalidValueError(opt, "Integer expected")
	}
	return i, true, nil
}

func getStringWithOption(with value.Value, opt string, optional bool) (string, bool, error) {
	v, found := with.Field(opt)
	if !found || v.Type() != value.STRING {
		if !found && optional {
			return "", false, nil
		}
		return "", true, errors.NewWithInvalidValueError(opt, "String expected")
	}
	return v.ToString(), true, nil
}

func getBoolWithOption(with value.Value, opt string, optional bool) (bool, bool, error) {
	v, found := with.Field(opt)
	if !found || v.Type() != value.BOOLEAN {
		if !found && optional {
			return false, false, nil
		}
		return false, true, errors.NewWithInvalidValueError(opt, "Boolean expected")
	}
	return v.Truth(), true, nil
}
