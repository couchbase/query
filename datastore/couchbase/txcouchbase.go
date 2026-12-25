//  Copyright 2020-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package couchbase

import (
	"encoding/json"
	gerrors "errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/couchbase/gocbcore/v10"
	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/datastore/couchbase/gcagent"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/tenant"
	"github.com/couchbase/query/transactions"
	"github.com/couchbase/query/value"
)

func (s *store) StartTransaction(stmtAtomicity bool, context datastore.QueryContext) (dks map[string]bool, err errors.Error) {
	txContext, _ := context.GetTxContext().(*transactions.TranContext)
	if txContext == nil {
		return
	}

	if txContext.TxExpired() {
		return nil, errors.NewTransactionExpired(nil)
	}

	// Initalize  gocbcore-transactions first time
	if s.gcClient == nil {
		if err = initGocb(s); err != nil {
			return
		}
	}

	txMutations, _ := txContext.TxMutations().(*TransactionMutations)
	if stmtAtomicity {
		// statement level atomicity
		dks = make(map[string]bool, 8)
		if dks == nil {
			return nil, errors.NewMemoryAllocationError("StartTransaction()")
		}
		if txMutations != nil {
			// Get Delta keyspace names with in the transaction
			err = txMutations.DeltaKeyspaces(dks)
		}
		return
	} else {
		// Actual start transaction
		// Initalize new transaction mutations
		txMutations, err = NewTransactionMutations(txContext.TxImplicit(), txContext.MemoryQuota())
		if err != nil {
			return
		}

		defer func() {
			// protect from the panics
			if r := recover(); r != nil {
				err = errors.NewStartTransactionError(fmt.Errorf("Panic: %v", r), nil)
			}
		}()

		gcAgentTxs := s.gcClient.Transactions()
		if gcAgentTxs == nil {
			return nil, errors.NewStartTransactionError(gcagent.ErrNoInitTransactions, nil)
		}

		txnData := txContext.TxData()
		var transaction *gocbcore.Transaction

		resume, terr := isResumeTransaction(txnData)
		if terr != nil {
			return nil, errors.NewStartTransactionError(terr, nil)
		}

		oboUser := getUser(context)
		bucketAgentProvider := func(bucketName string) (*gocbcore.Agent, string, error) {
			return CollectionAgentProvider(bucketName, "_default", "_default", oboUser)
		}

		/*
			MB-72654: This closure is assigned to gocbcore's ResourceUnitCallback on gocbcore's Transaction structure.
			and then propagated to gocbcore's TransactionAttempt structure as its RecordResourceUnit callback.
			gocbcore cleanup may retain TransactionAttempt, and therefore this closure, well after
			commit or rollback completes. If the closure captures the execution context, that context
			will also be retained in memory. Because the execution context can be quite large, this can create high memory usage.
			Note for future implemenations: Keep this closure free of execution-context references.
		*/
		txUnitHandler := func(result *gocbcore.ResourceUnitResult) {
			// MB-72654: Commenting this out. This code is not needed anymore as it is related to serverless
			/*
				if result.ReadUnits > 0 {
					context.RecordKvRU(tenant.Unit(result.ReadUnits))
				}
				if result.WriteUnits > 0 {
					context.RecordKvWU(tenant.Unit(result.WriteUnits))
				}
			*/
		}
		if resume {
			atrCollectionName := txContext.AtrCollection()

			rtxConfig := &gocbcore.ResumeTransactionOptions{BucketAgentProvider: bucketAgentProvider,
				TransactionLogger: gcagent.NewGocbcoreTransactionLogger(),
			}
			rtxConfig.Internal.ResourceUnitCallback = txUnitHandler
			transaction, terr = gcAgentTxs.ResumeTransactionAttempt(txnData, rtxConfig)

			if terr == nil && atrCollectionName != "" {
				// If cluster/request level has atrCollectionName and resumed transaction
				// doesn't have atrlocation, set it.
				atrl := transaction.GetATRLocation()
				if atrl.Agent == nil && atrl.ScopeName == "" && atrl.CollectionName == "" {
					atrl.ScopeName, atrl.CollectionName, atrl.Agent,
						terr = AtrCollectionAgentPovider(atrCollectionName)
					if terr == nil {
						terr = transaction.SetATRLocation(atrl)
					}
				}
			}
		} else {
			txConfig := &gocbcore.TransactionOptions{ExpirationTime: txContext.TxTimeout(),
				DurabilityLevel:   gocbcore.TransactionDurabilityLevel(txContext.TxDurabilityLevel()),
				TransactionLogger: gcagent.NewGocbcoreTransactionLogger(),
			}
			txConfig.Internal.ResourceUnitCallback = txUnitHandler

			if txContext.KvTimeout() > 0 {
				txConfig.KeyValueTimeout = txContext.KvTimeout()
			}

			txConfig.CustomATRLocation.ScopeName, txConfig.CustomATRLocation.CollectionName,
				txConfig.CustomATRLocation.Agent, terr = AtrCollectionAgentPovider(txContext.AtrCollection())
			if terr != nil {
				return nil, errors.NewStartTransactionError(terr, nil)
			}
			txConfig.CustomATRLocation.OboUser = oboUser
			txConfig.BucketAgentProvider = bucketAgentProvider

			transaction, terr = gcAgentTxs.BeginTransaction(txConfig)
			if terr == nil {
				terr = transaction.NewAttempt()
			}
		}

		// no detach for resume
		if terr != nil {
			e, c := gcagent.ErrorType(terr, resume)
			return nil, errors.NewStartTransactionError(e, c)
		}

		if resume {
			var dataSize int64
			for _, mutation := range transaction.GetMutations() {
				var op MutateOp

				switch mutation.OpType {
				case gocbcore.TransactionStagedMutationInsert:
					op = MOP_INSERT
				case gocbcore.TransactionStagedMutationReplace:
					op = MOP_UPDATE
				case gocbcore.TransactionStagedMutationRemove:
					op = MOP_DELETE
				default:
					continue
				}
				qualifiedName := "default:" + mutation.BucketName + "." +
					mutation.ScopeName + "." + mutation.CollectionName

				dataSize = int64(len(mutation.Staged))
				_, err = txMutations.Add(op, qualifiedName, mutation.BucketName, mutation.ScopeName,
					mutation.CollectionName, "", uint32(0),
					string(mutation.Key), mutation.Staged, uint64(mutation.Cas), uint32(0), uint32(0),
					nil, nil, nil, dataSize)
				if err != nil {
					return
				}
			}
		}
		txMutations.SetTransaction(transaction, gcAgentTxs.Internal())
		txContext.SetTxMutations(txMutations)
		txContext.SetTxId(transaction.Attempt().ID, txContext.TxTimeout())
	}

	return
}

func (s *store) CommitTransaction(stmtAtomicity bool, context datastore.QueryContext) (errOut errors.Error) {
	txContext, _ := context.GetTxContext().(*transactions.TranContext)
	if txContext == nil {
		return nil
	}

	txMutations, _ := txContext.TxMutations().(*TransactionMutations)
	if txMutations == nil {
		return nil
	}

	if stmtAtomicity {
		// Statement level atomicity.
		return txMutations.MergeDeltaKeyspace()
	}

	if txContext.TxExpired() {
		return errors.NewTransactionExpired(nil)
	}

	var err, cerr error
	var wu tenant.Unit

	txContext.SetTxProgress(true)
	defer txContext.SetTxProgress(false)

	transaction := txMutations.Transaction()
	txId := transaction.Attempt().ID
	logging.Tracea(func() string { return fmt.Sprintf("=====%v=====Commit begin write========", txId) })

	// write all mutations to KV
	wu, err = txMutations.Write(context.GetReqDeadline())
	if s.gcClient != nil {
		atrl := transaction.GetATRLocation()
		s.gcClient.AddAtrLocation(&atrl)
	}
	logging.Tracea(func() string { return fmt.Sprintf("=====%v=====Commit end write (%v)========", txId, err) })
	if err != nil {
		if transaction != nil {
			var wg sync.WaitGroup
			wg.Add(1)
			rerr := transaction.Rollback(func(resErr error) {
				defer wg.Done()
			})
			if rerr == nil {
				wg.Wait()
			}
			txMutations.SetTransaction(nil, nil)
		}
		e, c := gcagent.ErrorType(err, false)
		if ce, ok := err.(errors.Error); ok && c == nil {
			c = ce.Cause()
		}
		return errors.NewCommitTransactionError(e, c)
	}
	if wu > 0 {
		context.RecordKvWU(wu)
	}

	if transaction != nil {
		var wg sync.WaitGroup

		defer func() {
			// protect from the panics
			if r := recover(); r != nil {
				errOut = errors.NewCommitTransactionError(fmt.Errorf("Panic: %v", r), nil)
			}
		}()

		logging.Tracea(func() string { return fmt.Sprintf("=====%v=====Actual Commit begin========", txId) })
		wg.Add(1)
		err = transaction.Commit(func(resErr error) {
			defer wg.Done()
			cerr = resErr
		})

		txMutations.SetTransaction(nil, nil)
		if err == nil {
			wg.Wait()
			if cerr != nil {
				err = cerr
			}
		} else {
			// commit request failed. rollback
			rerr := transaction.Rollback(func(resErr error) {
				defer wg.Done()
			})
			if rerr == nil {
				wg.Wait()
			}
		}

		logging.Tracea(func() string { return fmt.Sprintf("=====%v=====Actual Commit end========", txId) })

	} else {
		err = gcagent.ErrNoTransaction
	}

	releaseTxMutations(txContext, txMutations)

	if err != nil {
		e, c := gcagent.ErrorType(err, false)
		if terr, ok := err.(*gocbcore.TransactionOperationFailedError); ok {
			switch terr.ToRaise() {
			case gocbcore.TransactionErrorReasonTransactionExpired:
				return errors.NewTransactionExpired(c)
			case gocbcore.TransactionErrorReasonTransactionCommitAmbiguous:
				return errors.NewAmbiguousCommitTransactionError(e, c)
			case gocbcore.TransactionErrorReasonTransactionFailedPostCommit:
				return errors.NewPostCommitTransactionError(e, c)
				// context.Warning(errors.NewPostCommitTransactionWarning(e, c))
				// return nil
			}
		}
		return errors.NewCommitTransactionError(e, c)
	}

	return nil
}

func (s *store) RollbackTransaction(stmtAtomicity bool, context datastore.QueryContext, sname string) (errOut errors.Error) {
	txContext, _ := context.GetTxContext().(*transactions.TranContext)
	if txContext == nil {
		return nil
	}

	txMutations, _ := txContext.TxMutations().(*TransactionMutations)
	if txMutations == nil {
		return nil
	}

	if !txMutations.TranImplicit() && (stmtAtomicity || sname != "") {
		if sname != "" && txContext.TxExpired() {
			return errors.NewTransactionExpired(nil)
		}
		// Statement level atomicity or savepoint rollback
		slog, sindex, undo, err := txMutations.GetSavepointRange(sname)
		if err == nil && undo {
			err = txMutations.UndoLog(slog, sindex)
		}
		return err
	}
	if ok := txContext.SetTxProgress(true); !ok {
		// Cleanup & Rollback (one of them will cleanup)
		return nil
	}
	defer txContext.SetTxProgress(false)

	var err, cerr error

	transaction := txMutations.Transaction()
	if transaction != nil {
		if s.gcClient != nil {
			atrl := transaction.GetATRLocation()
			s.gcClient.AddAtrLocation(&atrl)
		}

		var wg sync.WaitGroup

		defer func() {
			// protect from the panics
			if r := recover(); r != nil {
				errOut = errors.NewRollbackTransactionError(fmt.Errorf("Panic: %v", r), nil)
			}
		}()
		txId := transaction.Attempt().ID
		logging.Tracea(func() string { return fmt.Sprintf("=====%v=====Actual Rollback begin========", txId) })

		wg.Add(1)
		err = transaction.Rollback(func(resErr error) {
			defer wg.Done()
			cerr = resErr
		})
		logging.Tracea(func() string { return fmt.Sprintf("=====%v=====Actual Rollback end (%v) ========", txId, err) })
		txMutations.SetTransaction(nil, nil)
		if err == nil {
			wg.Wait()
			if cerr != nil {
				err = cerr
			}
		}
	} else {
		err = gcagent.ErrNoTransaction
	}

	releaseTxMutations(txContext, txMutations)

	if err != nil {
		e, c := gcagent.ErrorType(err, false)
		return errors.NewRollbackTransactionError(e, c)
	}

	return nil
}

// Delta keyspace scan
func (s *store) TransactionDeltaKeyScan(keyspace string, conn *datastore.IndexConnection) {
	defer conn.Sender().Close()
	var keys map[string]bool
	var err errors.Error

	if context := conn.QueryContext(); context != nil {
		if txContext, _ := context.GetTxContext().(*transactions.TranContext); txContext != nil {
			if txMutations, _ := txContext.TxMutations().(*TransactionMutations); txMutations != nil {
				keys, err = txMutations.GetDeltaKeyspaceKeys(keyspace)
				if err != nil {
					conn.Fatal(err)
					return
				}
			}
		}
	}

	for k, ok := range keys {
		ie := &datastore.IndexEntry{PrimaryKey: k}
		if ok {
			ie.MetaData = value.NULL_VALUE
		}
		if !conn.Sender().SendEntry(ie) {
			return
		}
	}
}

func (s *store) SetSavepoint(stmtAtomicity bool, context datastore.QueryContext, sname string) errors.Error {
	if sname == "" {
		return nil
	}

	txContext, _ := context.GetTxContext().(*transactions.TranContext)
	if txContext == nil {
		return nil
	}

	if txContext.TxExpired() {
		return errors.NewTransactionExpired(nil)
	}

	txMutations, _ := txContext.TxMutations().(*TransactionMutations)
	if txMutations == nil {
		return nil
	}

	return txMutations.SetSavepoint(sname)
}

func (ks *keyspace) txReady(txContext *transactions.TranContext) errors.Error {
	if txContext != nil && txContext.TxExpired() {
		return errors.NewTransactionExpired(nil)
	}

	// gocbcore agent is present
	if ks.agentProvider != nil {
		return nil
	}

	ks.Lock()
	defer ks.Unlock()

	if ks.agentProvider != nil {
		return nil
	}

	// create gocbcore agent
	var err error
	ks.agentProvider, err = ks.namespace.store.gcClient.CreateAgentProvider(ks.name)
	if err != nil {
		return errors.NewGCAgentError(err, "creation")
	}
	return nil
}

func (ks *keyspace) txFetch(fullName, qualifiedName, scopeName, collectionName, user string, collId uint32, keys []string,
	fetchMap map[string]value.AnnotatedValue, context datastore.QueryContext, subPaths []string, sdkKvInsert bool,
	txContext *transactions.TranContext) errors.Errors {

	err := ks.txReady(txContext)
	if err != nil {
		return errors.Errors{err}
	}

	var transaction *gocbcore.Transaction
	fkeys := keys
	rollback := false
	sdkKv, sdkCas, sdkTxnMeta := GetTxDataValues(context.TxDataVal())
	if txMutations, _ := txContext.TxMutations().(*TransactionMutations); txMutations != nil {
		var err errors.Error
		var flag bool
		mvs := make(map[string]*MutationValue, len(keys))
		transaction = txMutations.Transaction()
		rollback = !txMutations.TranImplicit()

		// Fetch the keys from delta  keyspace
		fkeys, flag, err = txMutations.Fetch(qualifiedName, keys, mvs)
		if flag {
			defer _STRING_POOL.Put(fkeys)
		}

		if err != nil {
			return errors.Errors{err}
		}

		if sdkKv && sdkCas != 0 && len(keys) == 1 {
			// Transformed SDK REPLACE, DELETE with CAS don't read the document
			k := keys[0]
			if len(fkeys) == 0 && txMutations.IsDeletedMutation(qualifiedName, k) {
				return errors.Errors{errors.NewKeyNotFoundError(k, "", nil)}
			} else if len(fkeys) == 1 {
				mvs[k] = &MutationValue{Val: value.NewValue(nil), Cas: sdkCas, TxnMeta: sdkTxnMeta}
				fkeys = fkeys[0:0]
			}
		}

		for k, mv := range mvs {
			av := value.NewAnnotatedValue(mv.Val)
			av.SetMetaField(value.META_KEYSPACE, fullName)
			av.SetMetaField(value.META_CAS, mv.Cas)
			av.SetMetaField(value.META_TYPE, "json")
			av.SetMetaField(value.META_FLAGS, uint32(0))
			av.SetMetaField(value.META_EXPIRATION, mv.Expiration)
			if mv.TxnMeta != nil {
				av.SetMetaField(value.META_TXNMETA, mv.TxnMeta)
			}
			av.SetId(k)
			fetchMap[k] = av
		}
	}

	if len(fkeys) > 0 {
		// Transformed SDK operation, don't ignore key not found error (except insert check)
		notFoundErr := sdkKv && !sdkKvInsert
		// fetch the keys that are not present in delta keyspace

		errs := ks.agentProvider.TxGet(transaction, fullName, ks.name, scopeName, collectionName,
			user, collId, fkeys, subPaths, context.GetReqDeadline(), false, notFoundErr, fetchMap)
		// TODO TENANT
		context.RecordKvRU(1)
		if len(errs) > 0 {
			if notFoundErr &&
				(gerrors.Is(errs[0], gocbcore.ErrDocumentNotFound) || gerrors.Is(errs[0], gocbcore.ErrDocumentNotFound)) {
				_, c := gcagent.ErrorType(errs[0], rollback)
				return errors.Errors{errors.NewKeyNotFoundError(fkeys[0], "", c)}
			}

			var rerrs errors.Errors
			for _, e := range errs {
				e1, c := gcagent.ErrorType(e, rollback)
				rerrs = append(rerrs, errors.NewTransactionFetchError(e1, c))
			}
			return rerrs
		}
	}

	return nil
}

func (ks *keyspace) txPerformOp(op MutateOp, qualifiedName, scopeName, collectionName, user string, collId uint32,
	pairs value.Pairs, preserveMutations bool, context datastore.QueryContext, txContext *transactions.TranContext) (
	mCount int, mPairs value.Pairs, errs errors.Errors) {

	err := ks.txReady(txContext)
	if err != nil {
		return 0, nil, append(errs, err)
	}

	txMutations := txContext.TxMutations().(*TransactionMutations)
	var fetchMap map[string]value.AnnotatedValue
	sdkKv, sdkCas, _ := GetTxDataValues(context.TxDataVal())
	sdkKvInsert := sdkKv && op == MOP_INSERT

	if op == MOP_UPSERT || sdkKvInsert {
		// SDK INSERT check key in KV by reading
		// UPSERT check keys and transform to INSERT or UPDATE

		fetchMap = make(map[string]value.AnnotatedValue, len(pairs))
		fkeys := _STRING_POOL.GetCapped(len(pairs))
		for _, kv := range pairs {
			fkeys = append(fkeys, kv.Name)
		}
		errs := ks.txFetch("", qualifiedName, scopeName, collectionName, user, collId,
			fkeys, fetchMap, context, nil, sdkKvInsert, txContext)
		_STRING_POOL.Put(fkeys)
		if len(errs) > 0 {
			return 0, nil, errs
		}
	}

	// number of successfully mutated pairs
	mCount = 0

	if preserveMutations {
		mPairs = make(value.Pairs, 0, len(pairs))
	}

	var retCas uint64
	for _, kv := range pairs {
		var data interface{}
		var exptime int
		var dataSize int64

		if op != MOP_DELETE {
			if hasExpirationOrXattrs(kv.Options) {
				return 0, nil, append(errs, errors.NewTransactionXattrsError())
			}
		}

		key := kv.Name
		val := kv.Value
		metaVal := val // value that has cas, txnMeta
		nop := op

		if val != nil && val.Type() == value.BINARY {
			return 0, nil, append(errs, errors.NewBinaryDocumentMutationError(MutateOpNames[op], key))
		}

		if op != MOP_DELETE {
			data = val.ActualForIndex()
			dataSize = int64(val.Size())
			exptime, _ = getExpiration(kv.Options)
		}

		if op == MOP_INSERT || op == MOP_UPSERT {
			// INSERT, UPSERT transform to INSERT or UPDATE
			if av, ok := fetchMap[key]; ok {
				if op == MOP_UPSERT {
					nop = MOP_UPDATE
				} else {
					return 0, nil, append(errs, errors.NewDuplicateKeyError(key, "", nil))
				}
				metaVal = av // kv retains the new value for RETURNING
			} else {
				nop = MOP_INSERT
			}
		}

		must := (nop == MOP_UPDATE || nop == MOP_DELETE)
		cas, _, txnMeta, err1 := getMeta(kv.Name, metaVal, must)
		if err1 == nil && must {
			if sdkKv && sdkCas != cas {
				return 0, nil, append(errs, errors.NewScasMismatch(MutateOpNames[op], kv.Name, sdkCas, cas))
			}
		}

		if err1 != nil {
			return 0, nil, append(errs, errors.NewTransactionError(err1, MutateOpNames[op]))
		}

		if nop == MOP_INSERT {
			txnMeta = nil
		}

		// Add to mutations
		retCas, err = txMutations.Add(nop, qualifiedName, ks.name, scopeName, collectionName, user, collId,
			key, data, cas, MV_FLAGS_WRITE, uint32(exptime), txnMeta, nil, ks, dataSize)

		if err != nil {
			return 0, nil, append(errs, err)
		}

		if retCas > 0 && !SetMetaCas(val, retCas) {
			return 0, nil, append(errs, errors.NewTransactionError(fmt.Errorf("Setting return cas error"), MutateOpNames[op]))
		}

		// upsert and not already in the fetchMap then add so that same upsert key will make it update in same statement
		if op == MOP_UPSERT {
			if _, ok := fetchMap[key]; !ok {
				fetchMap[key] = val.(value.AnnotatedValue)
			}
		}

		mCount++
		if preserveMutations {
			mPairs = append(mPairs, kv)
		}

	}

	if txMutations.TranImplicit() {
		// implict transaction write the current batch
		wu, terr := txMutations.Write(context.GetReqDeadline())
		if terr != nil {
			e, c := gcagent.ErrorType(terr, false)
			return 0, nil, append(errs, errors.NewTransactionStagingError(e, c))
		}
		if wu > 0 {
			context.RecordKvWU(wu)
		}
	}

	return
}

func GetTxDataValues(txDataVal value.Value) (kv bool, cas uint64, txnMeta interface{}) {
	if txDataVal != nil {
		if v, ok := txDataVal.Field("kv"); ok {
			kv, _ = v.Actual().(bool)
		}

		if v, ok := txDataVal.Field("cas"); ok && v.Type() == value.NUMBER {
			cas = uint64(value.AsNumberValue(v).Int64())
		}

		if v, ok := txDataVal.Field("scas"); ok && v.Type() == value.STRING {
			s, _ := v.Actual().(string)
			if u64, err := strconv.ParseUint(s, 10, 64); err == nil {
				cas = u64
			}
		}

		if v, ok := txDataVal.Field("txnMeta"); ok && v.Type() != value.MISSING {
			txnMeta, _ = v.MarshalJSON()
		}
	}
	return
}

func isResumeTransaction(b []byte) (bool, error) {
	if len(b) == 0 {
		return false, nil
	}

	type jsonSerializedAttempt struct {
		ID struct {
			Transaction string `json:"txn"`
			Attempt     string `json:"atmpt"`
		} `json:"id"`
	}

	var txData jsonSerializedAttempt

	if err := json.Unmarshal(b, &txData); err != nil {
		return false, err
	}

	return txData.ID.Transaction != "", nil
}

func AtrCollectionAgentPovider(atrCollection string) (string, string, *gocbcore.Agent, error) {
	if atrCollection == "" {
		return "", "", nil, nil
	}
	path, err := algebra.NewVariablePathWithContext(atrCollection, "default", "")
	if err != nil {
		return "", "", nil, err
	}

	agent, _, cerr := CollectionAgentProvider(path.Bucket(), path.Scope(), path.Keyspace(), "")
	return path.Scope(), path.Keyspace(), agent, cerr
}

func CollectionAgentProvider(bucketName, scpName, collName, oboUser string) (*gocbcore.Agent, string, error) {
	if bucketName == "" || scpName == "" || collName == "" {
		return nil, oboUser, fmt.Errorf("Not valid collection : `%v`.`%v`.`%v`", bucketName, scpName, collName)
	}

	ks, cerr := datastore.GetKeyspace("default", bucketName, scpName, collName)
	if cerr != nil {
		return nil, oboUser, cerr
	}

	coll, ok := ks.(*collection)
	if !ok {
		return nil, oboUser, fmt.Errorf("%v is not a collection", ks.QualifiedName())
	}

	if cerr = coll.bucket.txReady(nil); cerr != nil {
		return nil, oboUser, cerr.GetICause()
	}
	return coll.bucket.agentProvider.Agent(), oboUser, nil
}

func initGocb(s *store) (err errors.Error) {
	var certFile string
	var caFile string
	var keyFile string
	var passphrase []byte
	var internalClientCertFile string
	var internalClientKeyFile string
	var internalClientPassphrase []byte

	if s.connSecConfig != nil &&
		s.connSecConfig.ClusterEncryptionConfig.EncryptData {
		certFile = s.connSecConfig.CertFile
		caFile = s.connSecConfig.CAFile
		keyFile = s.connSecConfig.KeyFile
		passphrase = s.connSecConfig.TLSConfig.PrivateKeyPassphrase

		// Include the internal client cert if n2n encryption is enabled and
		// client certificate authentication is set to Mandatory or Hybrid
		if s.connSecConfig.TLSConfig.ShouldClientsUseClientCert {
			internalClientCertFile = s.connSecConfig.InternalClientCertFile
			internalClientKeyFile = s.connSecConfig.InternalClientKeyFile
			internalClientPassphrase = s.connSecConfig.TLSConfig.ClientPrivateKeyPassphrase
		}

	}

	tranSettings := datastore.GetTransactionSettings()
	txConfig := &gocbcore.TransactionsConfig{
		ExpirationTime:        tranSettings.TxTimeout(),
		CleanupWindow:         tranSettings.CleanupWindow(),
		CleanupClientAttempts: tranSettings.CleanupClientAttempts(),
		CleanupLostAttempts:   tranSettings.CleanupLostAttempts(),
		BucketAgentProvider: func(bucketName string) (*gocbcore.Agent, string, error) {
			return CollectionAgentProvider(bucketName, "_default", "_default", "")
		},
	}

	txConfig.Internal.EnableNonFatalGets = true
	txConfig.Internal.EnableParallelUnstaging = true

	// don't raise error not able to setup ATR Collection.
	txConfig.CustomATRLocation.ScopeName, txConfig.CustomATRLocation.CollectionName,
		txConfig.CustomATRLocation.Agent, _ = AtrCollectionAgentPovider(tranSettings.AtrCollection())

	logging.Infof("Transaction Initialization: ExpirationTime: %v, CleanupWindow: %v, CleanupClientAttempts: %v, "+
		"CleanupLostAttempts: %v", txConfig.ExpirationTime, txConfig.CleanupWindow, txConfig.CleanupClientAttempts,
		txConfig.CleanupLostAttempts)

	client, cerr := gcagent.NewClient(s.URL(),
		caFile,
		certFile,
		keyFile,
		passphrase,
		s.connSecConfig.ClusterEncryptionConfig.EncryptData,
		s.connSecConfig.TLSConfig.ShouldClientsUseClientCert,
		internalClientCertFile,
		internalClientKeyFile,
		internalClientPassphrase)
	s.nslock.Lock()
	defer s.nslock.Unlock()

	if s.gcClient != nil {
		if client != nil {
			client.Close()
		}
		return
	}

	if client == nil {
		err = errors.NewGCAgentError(cerr, "client initialization")
		logging.Errorf(err.Error())
		return err
	}
	cerr = client.InitTransactions(txConfig)
	if cerr != nil {
		client.Close()
		s.gcClient = nil
		return errors.NewTransactionError(cerr, "Transaction initialization failed")
	}

	s.gcClient = client

	return nil
}

// Release the transaction mutations at the end of commit and rollback.
// Unset them first: this waits for readers such as GET /admin/transactions/{txid}, and no new
// reader gets them, so none uses them once they are emptied and recycled.
func releaseTxMutations(txContext *transactions.TranContext, txMutations *TransactionMutations) {
	txContext.SetTxMutations(nil)
	var memSize int64
	txMutations.DeleteAll(true, &memSize)
	txMutations.Recycle()
}
