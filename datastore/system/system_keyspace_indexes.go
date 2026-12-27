//  Copyright 2013-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package system

import (
	"strings"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/expression/parser"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/timestamp"
	"github.com/couchbase/query/value"
)

type indexKeyspace struct {
	keyspaceBase
	skipSystem bool
	store      datastore.Datastore
	indexer    datastore.Indexer
}

func (b *indexKeyspace) Release(close bool) {
}

func (b *indexKeyspace) NamespaceId() string {
	return b.namespace.Id()
}

func (b *indexKeyspace) Id() string {
	return b.Name()
}

func (b *indexKeyspace) Name() string {
	return b.name
}

func handleKeyspace(keyspace datastore.Keyspace, warnF func(err errors.Error), includeResults bool, handleF func(id string),
	includeSeqScan bool) errors.Error {

	if keyspace.IsExternalCollection() {
		return nil
	}
	indexers, excp := keyspace.Indexers()
	if excp == nil {
		for _, indexer := range indexers {
			if !includeSeqScan && indexer.Name() == datastore.SEQ_SCAN {
				continue
			}
			err := indexer.Refresh()
			if err == nil {

				indexIds, err := indexer.IndexIds()
				if err == nil {
					if includeResults {
						for _, indexId := range indexIds {
							handleF(indexId)
						}
					} else {
						if len(indexIds) > 0 {
							warnF(errors.NewSystemFilteredRowsWarning("system:indexes"))
						}
					}
				}
			} else {
				warnF(errors.NewSystemDatastoreError(err, ""))
			}
		}
	}
	return excp
}

func (b *indexKeyspace) Count(context datastore.QueryContext) (int64, errors.Error) {
	var namespace datastore.Namespace
	var bucket datastore.Bucket
	var scope datastore.Scope
	var keyspace datastore.Keyspace
	var objects []datastore.Object

	count := int64(0)
	namespaceIds, excp := b.store.NamespaceIds()
	if excp == nil {

		// this access check is done to check if the user has system catalog permissions
		// i.e if checking permissions on individual entities in the system keyspace can be avoided.
		// thus consider this check an internal action.
		canAccessAll := canAccessSystemTables(context, true)

		includeSeqScan := b.Name() == KEYSPACE_NAME_ALL_INDEXES
	loop:
		for _, namespaceId := range namespaceIds {
			namespace, excp = b.store.NamespaceById(namespaceId)
			if excp != nil {
				break loop
			}
			objects, excp = namespace.Objects(context.Credentials(), nil, true)
			if excp != nil {
				break loop
			}
			for _, object := range objects {
				includeDefaultKeyspace := canAccessAll || (canRead(context, namespace.Datastore(), namespaceId, object.Id) &&
					canListIndexes(context, namespace.Datastore(), namespaceId, object.Id))

				if object.IsKeyspace {
					keyspace, excp = namespace.KeyspaceById(object.Id)
					if excp == nil {
						excp = handleKeyspace(keyspace, func(err errors.Error) {
							context.Warning(err)
						}, includeDefaultKeyspace, func(id string) {
							count++
						}, includeSeqScan)
					}
					if excp != nil {
						break loop
					}
				}
				if object.IsBucket {
					bucket, excp = namespace.BucketById(object.Id)
					if excp != nil {
						break loop
					}
					scopeIds, _ := bucket.ScopeIds()
					for _, scopeId := range scopeIds {
						scope, excp = bucket.ScopeById(scopeId)
						if scope != nil {
							includeScope := includeDefaultKeyspace ||
								(canRead(context, namespace.Datastore(), namespaceId, object.Id, scopeId) &&
									canListIndexes(context, namespace.Datastore(), namespaceId, object.Id, scopeId))
							keyspaceIds, _ := scope.KeyspaceIds()
							for _, keyspaceId := range keyspaceIds {

								// If required skip counting indexes on system collection i.e those that are prefixed with '_'
								if b.skipSystem && keyspaceId[0] == '_' {
									continue
								}

								keyspace, excp = scope.KeyspaceById(keyspaceId)
								if excp == nil {

									includeResults := includeScope ||
										(canRead(context, namespace.Datastore(), namespaceId, object.Id, scopeId, keyspaceId) &&
											canListIndexes(context, namespace.Datastore(), namespaceId, object.Id,
												scopeId, keyspaceId))
									excp = handleKeyspace(keyspace, func(err errors.Error) {
										context.Warning(err)
									}, includeResults, func(id string) {
										count++
									}, includeSeqScan)
								}
								if excp != nil {
									break loop
								}
							}
						}
					}
				}
			}
		}
	}
	if excp == nil {
		return count, nil
	}
	return 0, errors.NewSystemDatastoreError(excp, "")
}

func (b *indexKeyspace) Size(context datastore.QueryContext) (int64, errors.Error) {
	return -1, nil
}

func (b *indexKeyspace) Indexer(name datastore.IndexType) (datastore.Indexer, errors.Error) {
	return b.indexer, nil
}

func (b *indexKeyspace) Indexers() ([]datastore.Indexer, errors.Error) {
	return []datastore.Indexer{b.indexer}, nil
}

func splitIndexId(id string) (errors.Error, []string) {
	ids := strings.SplitN(id, "/", 5)
	if len(ids) != 3 && len(ids) != 5 {
		return errors.NewSystemMalformedKeyError(id, "system:indexes"), nil
	}
	return nil, ids
}

func (b *indexKeyspace) Fetch(keys []string, keysMap map[string]value.AnnotatedValue,
	context datastore.QueryContext, subPaths []string, projection []string, useSubDoc bool) (errs errors.Errors) {

	canAccess := fetchAccess(context, b.store, func(context datastore.QueryContext, ds datastore.Datastore, elems ...string) bool {
		return canRead(context, ds, elems...) && canListIndexes(context, ds, elems...)
	})
	for _, key := range keys {
		err, elems := splitIndexId(key)
		if err != nil {
			errs = append(errs, err)
			continue
		}

		// the last element is the index
		if !canAccess(elems[:len(elems)-1]...) {
			context.Warning(errors.NewSystemFilteredRowsWarning("system:" + b.Name()))
			continue
		}
		if len(elems) == 3 {
			err = b.fetchOne(key, keysMap, elems[0], elems[1], elems[2])
		} else {
			err = b.fetchOneCollection(key, keysMap, elems[0], elems[1], elems[2], elems[3], elems[4])
		}

		if err != nil {
			errs = append(errs, err)
			continue
		}
	}

	return
}

func (b *indexKeyspace) fetchOne(key string, keysMap map[string]value.AnnotatedValue,
	namespaceId string, keyspaceId string, indexId string) errors.Error {

	namespace, err := b.store.NamespaceById(namespaceId)
	if err != nil {
		if errors.IsNotFoundError("", err) {
			return nil
		}
		return err
	}

	keyspace, err := namespace.KeyspaceById(keyspaceId)
	if err != nil {
		if errors.IsNotFoundError("", err) {
			return nil
		}
		return err
	}

	if keyspace.IsExternalCollection() {
		return nil
	}

	indexers, err := keyspace.Indexers()
	if err != nil {
		if errors.IsNotFoundError("", err) {
			return nil
		}
		logging.Infof("Indexer returned error %v", err)
		return err
	}

	for _, indexer := range indexers {
		index, err := indexer.IndexById(indexId)
		if err != nil {
			continue
		}

		fields, err := datastore.IndexInfoDoc(index, keyspace.Id(), "", "", namespace.Name(), namespace.Id(), b.store.URL())
		if err != nil {
			if errors.IsNotFoundError("", err) {
				continue
			}
			return err
		}

		doc := value.NewAnnotatedValue(fields)
		doc.SetMetaField(value.META_KEYSPACE, b.fullName)
		doc.SetId(key)

		keysMap[key] = doc
	}

	return nil
}

func (b *indexKeyspace) fetchOneCollection(key string, keysMap map[string]value.AnnotatedValue,
	namespaceId string, bucketId string, scopeId string, keyspaceId string, indexId string) errors.Error {

	// this should never happen, but if it does, we skip silently system collections
	// (not an error, they are just not part of the result set)
	if b.skipSystem && keyspaceId[0] == '_' {
		return nil
	}

	namespace, err := b.store.NamespaceById(namespaceId)
	if err != nil {
		if errors.IsNotFoundError("", err) {
			return nil
		}
		return err
	}
	bucket, err := namespace.BucketById(bucketId)
	if err != nil {
		if errors.IsNotFoundError("", err) {
			return nil
		}
		return err
	}
	scope, err := bucket.ScopeById(scopeId)
	if err != nil {
		if errors.IsNotFoundError("", err) {
			return nil
		}
		return err
	}
	keyspace, err := scope.KeyspaceById(keyspaceId)
	if err != nil {
		if errors.IsNotFoundError("", err) {
			return nil
		}
		return err
	}
	if keyspace.IsExternalCollection() {
		return nil
	}

	indexers, err := keyspace.Indexers()
	if err != nil {
		if errors.IsNotFoundError("", err) {
			return nil
		}
		logging.Infof("Indexer returned error %v", err)
		return err
	}

	for _, indexer := range indexers {
		index, err := indexer.IndexById(indexId)
		if err != nil {
			continue
		}

		fields, err := datastore.IndexInfoDoc(index, keyspace.Id(), scope.Id(), bucket.Id(), namespace.Name(), namespace.Id(), b.store.URL())
		if err != nil {
			if errors.IsNotFoundError("", err) {
				continue
			}
			return err
		}

		doc := value.NewAnnotatedValue(fields)
		doc.SetMetaField(value.META_KEYSPACE, b.fullName)
		doc.SetId(key)

		keysMap[key] = doc
	}

	return nil
}

func newIndexesKeyspace(p *namespace, store datastore.Datastore, name string, skipSystem bool) (*indexKeyspace, errors.Error) {
	b := new(indexKeyspace)
	b.store = store
	b.skipSystem = skipSystem
	setKeyspaceBase(&b.keyspaceBase, p, name)

	primary := &indexIndex{name: PRIMARY_INDEX_NAME, keyspace: b, primary: true}
	b.indexer = newSystemIndexer(b, primary)
	setIndexBase(&primary.indexBase, b.indexer)

	// add a secondary index on `bucket_id`
	expr, err := parser.Parse(`bucket_id`)

	if err == nil {
		key := expression.Expressions{expr}
		buckets := &indexIndex{
			name:     "#buckets",
			keyspace: b,
			primary:  false,
			idxKey:   key,
		}
		setIndexBase(&buckets.indexBase, b.indexer)
		b.indexer.(*systemIndexer).AddIndex(buckets.name, buckets)
	} else {
		return nil, errors.NewSystemDatastoreError(err, "")
	}

	return b, nil
}

type indexIndex struct {
	indexBase
	name     string
	keyspace *indexKeyspace
	primary  bool
	idxKey   expression.Expressions
}

func (pi *indexIndex) KeyspaceId() string {
	return pi.keyspace.Id()
}

func (pi *indexIndex) Id() string {
	return pi.Name()
}

func (pi *indexIndex) Name() string {
	return pi.name
}

func (pi *indexIndex) Type() datastore.IndexType {
	return datastore.SYSTEM
}

func (pi *indexIndex) SeekKey() expression.Expressions {
	return nil
}

func (pi *indexIndex) RangeKey() expression.Expressions {
	return pi.idxKey
}

func (pi *indexIndex) RangeKey2() datastore.IndexKeys {
	if !pi.primary {
		rangeKey := &datastore.IndexKey{
			Expr: pi.idxKey[0],
		}

		// Set the IK_MISSING attribute as the index key can be missing in some entries in the system keyspace
		// Example: MB-55993 - the field "bucket_id" can be missing for some entries.
		rangeKey.SetAttribute(datastore.IK_MISSING, true)
		return datastore.IndexKeys{rangeKey}
	}
	return nil
}

func (pi *indexIndex) Condition() expression.Expression {
	return nil
}

func (pi *indexIndex) IsPrimary() bool {
	return pi.primary
}

func (pi *indexIndex) State() (state datastore.IndexState, msg string, err errors.Error) {
	return datastore.ONLINE, "", nil
}

func (pi *indexIndex) Statistics(requestId string, span *datastore.Span) (
	datastore.Statistics, errors.Error) {
	return nil, nil
}

func (pi *indexIndex) Drop(requestId string) errors.Error {
	return errors.NewSystemIdxNoDropError(nil, "")
}

func (pi *indexIndex) Scan(requestId string, span *datastore.Span, distinct bool, limit int64,
	cons datastore.ScanConsistency, vector timestamp.Vector, conn *datastore.IndexConnection) {
	var spanEvaluator compiledSpans
	var err errors.Error

	if span != nil && !pi.primary {
		spanEvaluator, err = compileSpan(span)
		if err != nil {
			conn.Error(err)
			conn.Sender().Close()
			return
		}
	}
	pi.scanEntries(requestId, spanEvaluator, limit, cons, vector, conn)
}

func (pi *indexIndex) Scan2(requestId string, spans datastore.Spans2, reverse, distinctAfterProjection,
	ordered bool, projection *datastore.IndexProjection, offset, limit int64, cons datastore.ScanConsistency,
	vector timestamp.Vector, conn *datastore.IndexConnection) {
	var spanEvaluator compiledSpans
	var err errors.Error

	if spans != nil && !pi.primary {
		spanEvaluator, err = compileSpan2(spans)
		if err != nil {
			conn.Error(err)
			conn.Sender().Close()
			return
		}
	}
	pi.scanEntries(requestId, spanEvaluator, limit, cons, vector, conn)
}

// Do the presented credentials authorize the user to read the namespace/keyspace bucket?
func canRead(context datastore.QueryContext, ds datastore.Datastore, elems ...string) bool {
	privs := auth.NewPrivileges()
	systemStore, ok := ds.(datastore.Systemstore)
	path := algebra.NewPathFromElements(elems).FullName()
	if ok && ds != nil {
		systemStore.PrivilegesFromPath(path, elems[1], auth.PRIV_QUERY_SELECT, privs)
	} else {
		privs.Add(path, auth.PRIV_QUERY_SELECT, auth.PRIV_PROPS_NONE)
	}

	// avoid logging an audit on authorization failures for an internal authorization action
	err := datastore.GetDatastore().AuthorizeInternal(privs, context.Credentials())
	res := err == nil
	return res
}

// Do the presented credentials authorize the user to list indexes of the namespace/keyspace bucket?
func canListIndexes(context datastore.QueryContext, ds datastore.Datastore, elems ...string) bool {
	privs := auth.NewPrivileges()
	path := algebra.NewPathFromElements(elems).FullName()
	systemStore, ok := ds.(datastore.Systemstore)
	if ok && ds != nil {
		systemStore.PrivilegesFromPath(path, elems[1], auth.PRIV_QUERY_SELECT, privs)
	} else {
		privs.Add(path, auth.PRIV_QUERY_LIST_INDEX, auth.PRIV_PROPS_NONE)
	}

	// avoid logging an audit on authorization failures for an internal authorization action
	err := datastore.GetDatastore().AuthorizeInternal(privs, context.Credentials())
	res := err == nil
	return res
}

func (pi *indexIndex) ScanEntries(requestId string, limit int64, cons datastore.ScanConsistency,
	vector timestamp.Vector, conn *datastore.IndexConnection) {
	pi.scanEntries(requestId, nil, limit, cons, vector, conn)
}

func (pi *indexIndex) scanEntries(requestId string, spanEvaluator compiledSpans, limit int64, cons datastore.ScanConsistency,
	vector timestamp.Vector, conn *datastore.IndexConnection) {
	var filter func(string) bool

	defer conn.Sender().Close()
	includeSeqScan := pi.keyspace.Name() == KEYSPACE_NAME_ALL_INDEXES
	namespaceIds, err := pi.keyspace.store.NamespaceIds()
	if err == nil {
		if !pi.primary && len(spanEvaluator) > 0 && !spanEvaluator.acceptMissing() {
			filter = func(name string) bool {
				return spanEvaluator.evaluate(name)
			}
		}
		canAccessAll := canAccessSystemTables(conn.QueryContext(), true)
		for _, namespaceId := range namespaceIds {
			namespace, err := pi.keyspace.store.NamespaceById(namespaceId)
			if err != nil {
				continue
			}
			objects, err := namespace.Objects(conn.QueryContext().Credentials(), filter, true)
			if err != nil {
				continue
			}
		loop:
			for _, object := range objects {
				includeDefaultKeyspace := canAccessAll ||
					(canRead(conn.QueryContext(), namespace.Datastore(), namespaceId, object.Id) &&
						canListIndexes(conn.QueryContext(), namespace.Datastore(), namespaceId, object.Id))
				if object.IsKeyspace && (len(spanEvaluator) == 0 || spanEvaluator.acceptMissing()) {
					keyspace, excp := namespace.KeyspaceById(object.Id)
					if excp == nil {
						keys := make(map[string]bool, 64)
						excp = handleKeyspace(keyspace, func(err errors.Error) {
							conn.Warning(err)
						}, includeDefaultKeyspace, func(id string) {
							key := makeId(namespaceId, object.Id, id)

							// avoid duplicates
							if !keys[key] {
								entry := datastore.IndexEntry{PrimaryKey: key}
								if !sendSystemKey(conn, &entry) {
									return
								}
								keys[key] = true
							}
						}, includeSeqScan)
						keys = nil
					}
					if excp != nil {
						continue loop
					}
				}
				if object.IsBucket {
					if len(spanEvaluator) != 0 && !spanEvaluator.evaluate(object.Id) {
						continue loop
					}
					bucket, excp := namespace.BucketById(object.Id)
					if excp != nil {
						continue loop
					}
					scopeIds, _ := bucket.ScopeIds()
					for _, scopeId := range scopeIds {
						scope, _ := bucket.ScopeById(scopeId)
						if scope != nil {
							includeScope := includeDefaultKeyspace ||
								(canRead(conn.QueryContext(), namespace.Datastore(), namespaceId, object.Id, scopeId) &&
									canListIndexes(conn.QueryContext(), namespace.Datastore(), namespaceId, object.Id, scopeId))
							keyspaceIds, _ := scope.KeyspaceIds()
							for _, keyspaceId := range keyspaceIds {
								if pi.keyspace.skipSystem && keyspaceId[0] == '_' {
									continue
								}

								keyspace, excp := scope.KeyspaceById(keyspaceId)
								if keyspace != nil {
									keys := make(map[string]bool, 64)
									includeResults := includeScope || (canRead(conn.QueryContext(), namespace.Datastore(),
										namespaceId, object.Id, scopeId, keyspaceId) &&
										canListIndexes(conn.QueryContext(), namespace.Datastore(), namespaceId, object.Id,
											scopeId, keyspaceId))
									excp = handleKeyspace(keyspace, func(err errors.Error) {
										conn.Warning(err)
									}, includeResults, func(id string) {
										key := makeId(namespaceId, object.Id, scopeId, keyspaceId, id)

										// avoid duplicates
										if !keys[key] {
											entry := datastore.IndexEntry{PrimaryKey: key}
											if !sendSystemKey(conn, &entry) {
												return
											}
											keys[key] = true
										}
									}, includeSeqScan)
									keys = nil
								}
								if excp != nil {
									continue loop
								}
							}
						}
					}
				}
			}
		}
	}
}
