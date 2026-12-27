//  Copyright 2013-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package system

import (
	"github.com/couchbase/query/audit"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/distributed"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/expression/parser"
	"github.com/couchbase/query/server"
	"github.com/couchbase/query/timestamp"
	"github.com/couchbase/query/value"
)

// audits the requests cancelled by a DELETE on system:active_requests; a variable, for tests
var auditRequestCancel = audit.SubmitRequestCancel

type activeRequestsKeyspace struct {
	keyspaceBase
	indexer datastore.Indexer
}

func (b *activeRequestsKeyspace) Release(close bool) {
}

func (b *activeRequestsKeyspace) NamespaceId() string {
	return b.namespace.Id()
}

func (b *activeRequestsKeyspace) Id() string {
	return b.Name()
}

func (b *activeRequestsKeyspace) Name() string {
	return b.name
}

func (b *activeRequestsKeyspace) Count(context datastore.QueryContext) (int64, errors.Error) {
	count := 0
	userName, err := userFromContext(context)
	if err != nil {
		return 0, err
	}
	distributed.RemoteAccess().GetRemoteKeys([]string{}, "active_requests", func(id string) bool {
		count++
		return true
	}, func(warn errors.Error) {
		if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) {
			context.Warning(warn)
		}
	}, distributed.Creds(userName), "")

	// an unrestricted user can count local requests without going through them
	if userName == "" {
		c, err := server.ActiveRequestsCount()
		return int64(c + count), err
	}
	server.ActiveRequestsForEach(func(name string, request server.Request) bool {
		if server.IsRequestOwner(request, userName) {
			count++
		}
		return true
	}, nil)
	return int64(count), nil
}

func (b *activeRequestsKeyspace) Size(context datastore.QueryContext) (int64, errors.Error) {
	return -1, nil
}

func (b *activeRequestsKeyspace) Indexer(name datastore.IndexType) (datastore.Indexer, errors.Error) {
	return b.indexer, nil
}

func (b *activeRequestsKeyspace) Indexers() ([]datastore.Indexer, errors.Error) {
	return []datastore.Indexer{b.indexer}, nil
}

func (b *activeRequestsKeyspace) Fetch(keys []string, keysMap map[string]value.AnnotatedValue,
	context datastore.QueryContext, subPaths []string, projection []string, useSubDoc bool) (errs errors.Errors) {
	// remote nodes restrict to the user too: no credentials (NO_CREDS) for an unrestricted user
	userName, err := userFromContext(context)
	if err != nil {
		return errors.Errors{err}
	}
	creds := distributed.Creds(userName)

	formData := map[string]interface{}{"duration_style": context.DurationStyle().String()}

	// now that the node name can change in flight, use a consistent one across fetches
	whoAmI := distributed.RemoteAccess().WhoAmI()
	for _, key := range keys {
		node, localKey := distributed.RemoteAccess().SplitKey(key)
		nodeName := decodeNodeName(node)

		// remote entry
		// the key goes into the URL path: GetRemoteDoc escapes it, so that it can't end the path and alter
		// or drop the impersonate parameter, which restricts the remote node to the user's own requests
		if len(nodeName) != 0 && nodeName != whoAmI {
			distributed.RemoteAccess().GetRemoteDoc(nodeName, localKey, "active_requests", "POST",
				func(doc map[string]interface{}) {
					t, ok := doc["timings"]
					if ok {
						delete(doc, "timings")
					}
					o, ook := doc["optimizerEstimates"]
					if ook {
						delete(doc, "optimizerEstimates")
					}
					remoteValue := value.NewAnnotatedValue(doc)
					remoteValue.SetField("node", node)
					remoteValue.SetMetaField(value.META_KEYSPACE, b.fullName)
					if ok {
						remoteValue.SetMetaField(value.META_PLAN,
							value.ApplyDurationStyleToValue(context.DurationStyle(), value.NewValue(t)))
					}
					if ook {
						remoteValue.SetMetaField(value.META_OPT_ESTIMATES, value.NewValue(o))
					}
					remoteValue.SetId(key)
					keysMap[key] = remoteValue
				},
				func(warn errors.Error) {
					// ignore "not found" errors
					if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) && !warn.ContainsText("object not found") {
						context.Warning(warn)
					}
				},
				creds, "", formData)
		} else {
			var item value.AnnotatedValue

			// local entry
			err := server.ActiveRequestsGet(localKey, func(request server.Request) {
				if !server.IsRequestOwner(request, userName) {
					return
				}

				ctrl := false
				ctr := request.Controls()
				if ctr == value.NONE {
					ctrl = server.GetControls()
				} else {
					ctrl = (ctr == value.TRUE)
				}

				itemMap := request.Format(context.DurationStyle(), ctrl, !request.Sensitive(), false)
				item = value.NewAnnotatedValue(itemMap)
				item.SetField("requestId", localKey)
				if node != "" {
					item.SetField("node", node)
				}
				item.SetMetaField(value.META_KEYSPACE, b.fullName)

				if v, ok := item.Field("timings"); ok {
					item.SetMetaField(value.META_PLAN, v)
					item.UnsetField("timings")
				}
				if v, ok := item.Field("optimizerEstimates"); ok {
					item.SetMetaField(value.META_OPT_ESTIMATES, v)
					item.UnsetField("optimizerEstimates")
				}
				item.SetId(key)
			})
			if err != nil {
				errs = append(errs, err)
			} else if item != nil {
				keysMap[key] = item
			}
		}
	}
	return
}

func (b *activeRequestsKeyspace) Delete(deletes value.Pairs, context datastore.QueryContext, preserveMutations bool) (
	int, value.Pairs, errors.Errors) {

	// remote nodes restrict to the user too: no credentials (NO_CREDS) for an unrestricted user
	userName, err := userFromContext(context)
	if err != nil {
		return 0, nil, errors.Errors{err}
	}
	creds := distributed.Creds(userName)

	// the requests cancelled, audited once all deletes are done
	// only those count as mutations
	var cancelled []audit.CancelledRequest
	var deleted value.Pairs

	// now that the node name can change in flight, use a consistent one across deletes
	whoAmI := distributed.RemoteAccess().WhoAmI()
	ownId := context.RequestId()
	for _, pair := range deletes {
		name := pair.Name
		node, localKey := distributed.RemoteAccess().SplitKey(name)
		nodeName := decodeNodeName(node)

		// remote entry
		local := len(nodeName) == 0 || nodeName == whoAmI
		if !local {

			// not part of a cluster: there is no remote node to cancel the request on
			if len(whoAmI) == 0 {
				continue
			}

			// the remote node fails the DELETE of a request it does not cancel, as finished or another user's:
			// the request counts as cancelled only when the DELETE succeeds. If its response is lost, a request
			// the remote node did cancel isn't audited here (the remote node still audits the REST DELETE).
			// If the node has become the local node since the deletes started, the request runs here
			var done bool
			done, local = remoteMutation(nodeName, "active_requests", "DELETE", localKey, "", creds,
				func(warn errors.Error) {

					// the remote node answers "not found" for a request that has finished or isn't the
					// user's: skip it silently, as for a local request
					if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) &&
						!warn.HasCause(errors.E_SYSTEM_STMT_NOT_FOUND) {
						context.Warning(warn)
					}
				})
			if done {
				cancelled = append(cancelled, audit.CancelledRequest{RequestId: localKey, Node: nodeName})
			} else if !local {
				continue
			}
		}

		// local entry
		if local {

			// the statement is one of the active requests: cancelling it would stop it before it
			// cancels the requests after it
			if ownId != "" && localKey == ownId {
				continue
			}

			// a request that completed after the scan is already gone: nothing to do
			if !server.ActiveRequestsDeleteFunc(localKey, func(request server.Request) bool {
				return server.IsRequestOwner(request, userName)
			}) {
				continue
			}
			auditNode := nodeName
			if len(auditNode) == 0 {
				auditNode = whoAmI
			}
			cancelled = append(cancelled, audit.CancelledRequest{RequestId: localKey, Node: auditNode})
		}

		if preserveMutations {
			deleted = append(deleted, pair)
		}
	}

	if len(cancelled) > 0 {
		auditRequestCancel(&audit.RequestCancelFields{
			Users:         datastore.CredsArray(context.Credentials()),
			RemoteAddress: context.RemoteAddr(),
			UserAgent:     context.UserAgent(),
			RequestId:     context.RequestId(),
			Cancelled:     cancelled,
		})
	}

	return len(cancelled), deleted, nil
}

func newActiveRequestsKeyspace(p *namespace) (*activeRequestsKeyspace, errors.Error) {
	b := new(activeRequestsKeyspace)
	setKeyspaceBase(&b.keyspaceBase, p, KEYSPACE_NAME_ACTIVE)

	primary := &activeRequestsIndex{
		name:     PRIMARY_INDEX_NAME,
		keyspace: b,
		primary:  true,
	}
	b.indexer = newSystemIndexer(b, primary)
	setIndexBase(&primary.indexBase, b.indexer)

	// add a secondary index on `node`
	expr, err := parser.Parse(`node`)

	if err == nil {
		key := expression.Expressions{expr}
		nodes := &activeRequestsIndex{
			name:     "#nodes",
			keyspace: b,
			primary:  false,
			idxKey:   key,
		}
		setIndexBase(&nodes.indexBase, b.indexer)
		b.indexer.(*systemIndexer).AddIndex(nodes.name, nodes)
	} else {
		return nil, errors.NewSystemDatastoreError(err, "")
	}

	return b, nil
}

type activeRequestsIndex struct {
	indexBase
	name     string
	keyspace *activeRequestsKeyspace
	primary  bool
	idxKey   expression.Expressions
}

func (pi *activeRequestsIndex) KeyspaceId() string {
	return pi.keyspace.Id()
}

func (pi *activeRequestsIndex) Id() string {
	return pi.Name()
}

func (pi *activeRequestsIndex) Name() string {
	return pi.name
}

func (pi *activeRequestsIndex) Type() datastore.IndexType {
	return datastore.SYSTEM
}

func (pi *activeRequestsIndex) SeekKey() expression.Expressions {
	return pi.idxKey
}

func (pi *activeRequestsIndex) RangeKey() expression.Expressions {
	return pi.idxKey
}

func (pi *activeRequestsIndex) Condition() expression.Expression {
	return nil
}

func (pi *activeRequestsIndex) IsPrimary() bool {
	return pi.primary
}

func (pi *activeRequestsIndex) State() (state datastore.IndexState, msg string, err errors.Error) {
	if pi.primary || distributed.RemoteAccess().WhoAmI() != "" {
		return datastore.ONLINE, "", nil
	} else {
		return datastore.OFFLINE, "", nil
	}
}

func (pi *activeRequestsIndex) Statistics(requestId string, span *datastore.Span) (
	datastore.Statistics, errors.Error) {
	return nil, nil
}

func (pi *activeRequestsIndex) Drop(requestId string) errors.Error {
	return errors.NewSystemIdxNoDropError(nil, "")
}

func (pi *activeRequestsIndex) Scan(requestId string, span *datastore.Span, distinct bool, limit int64,
	cons datastore.ScanConsistency, vector timestamp.Vector, conn *datastore.IndexConnection) {

	if span == nil || pi.primary {
		if err := setPrimaryKeyFilter(span, conn); err != nil {
			conn.Error(err)
			conn.Sender().Close()
			return
		}
		pi.ScanEntries(requestId, limit, cons, vector, conn)
	} else {
		var entry *datastore.IndexEntry
		var doSend bool

		defer conn.Sender().Close()

		spanEvaluator, err := compileSpan(span)
		if err != nil {
			conn.Error(err)
			return
		}

		// now that the node name can change in flight, use a consistent one across the scan
		whoAmI := encodeNodeName(distributed.RemoteAccess().WhoAmI())
		userName, err := userFromContext(conn.Context())
		if err != nil {
			conn.Error(err)
			return
		}
		creds := distributed.Creds(userName)
		process := func(name string, request server.Request) bool {
			doSend = server.IsRequestOwner(request, userName)
			if doSend {
				entry = &datastore.IndexEntry{
					PrimaryKey: distributed.RemoteAccess().MakeKey(whoAmI, name),
					EntryKey:   value.Values{value.NewValue(whoAmI)},
				}
			}
			return true
		}
		send := func() bool {
			if doSend {
				return sendSystemKey(conn, entry)
			}
			return true
		}

		idx := spanEvaluator.isEquals()
		if idx >= 0 {
			if spanEvaluator.key(idx) == whoAmI {
				server.ActiveRequestsForEach(process, send)
			} else {
				nodes := []string{decodeNodeName(spanEvaluator.key(idx))}
				distributed.RemoteAccess().GetRemoteKeys(nodes, "active_requests", func(id string) bool {
					n, _ := distributed.RemoteAccess().SplitKey(id)
					indexEntry := datastore.IndexEntry{
						PrimaryKey: id,
						EntryKey:   value.Values{value.NewValue(n)},
					}
					return sendSystemKey(conn, &indexEntry)
				}, func(warn errors.Error) {
					if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) {
						conn.Warning(warn)
					}
				}, creds, "")
			}
		} else {
			nodes := distributed.RemoteAccess().GetNodeNames()
			eligibleNodes := []string{}
			for _, node := range nodes {
				encodedNode := encodeNodeName(node)
				if spanEvaluator.evaluate(encodedNode) {
					if encodedNode == whoAmI {
						server.ActiveRequestsForEach(process, send)
					} else {
						eligibleNodes = append(eligibleNodes, node)
					}
				}
			}
			if len(eligibleNodes) > 0 {
				distributed.RemoteAccess().GetRemoteKeys(eligibleNodes, "active_requests", func(id string) bool {
					n, _ := distributed.RemoteAccess().SplitKey(id)
					indexEntry := datastore.IndexEntry{
						PrimaryKey: id,
						EntryKey:   value.Values{value.NewValue(n)},
					}
					return sendSystemKey(conn, &indexEntry)
				}, func(warn errors.Error) {
					if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) {
						conn.Warning(warn)
					}
				}, creds, "")
			}
		}
	}
}

func (pi *activeRequestsIndex) ScanEntries(requestId string, limit int64, cons datastore.ScanConsistency,
	vector timestamp.Vector, conn *datastore.IndexConnection) {
	var entry *datastore.IndexEntry
	var doSend bool

	defer conn.Sender().Close()

	// now that the node name can change in flight, use a consistent one across the scan
	whoAmI := encodeNodeName(distributed.RemoteAccess().WhoAmI())

	userName, err := userFromContext(conn.Context())
	if err != nil {
		conn.Error(err)
		return
	}
	creds := distributed.Creds(userName)
	process := func(name string, request server.Request) bool {
		doSend = server.IsRequestOwner(request, userName)
		if doSend {
			entry = &datastore.IndexEntry{PrimaryKey: distributed.RemoteAccess().MakeKey(whoAmI, name)}
		}
		return true
	}
	send := func() bool {
		if doSend {
			return sendSystemKey(conn, entry)
		}
		return true
	}
	server.ActiveRequestsForEach(process, send)

	distributed.RemoteAccess().GetRemoteKeys([]string{}, "active_requests", func(id string) bool {
		indexEntry := datastore.IndexEntry{PrimaryKey: id}
		return sendSystemKey(conn, &indexEntry)
	}, func(warn errors.Error) {
		if !warn.HasCause(errors.W_SYSTEM_REMOTE_NODE_NOT_FOUND) {
			conn.Warning(warn)
		}
	}, creds, "")
}
