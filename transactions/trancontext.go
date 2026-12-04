//  Copyright 2020-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package transactions

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/util"
)

const (
	_DEFAULT_DATE_FORMAT = "2006-01-02T15:04:05.999Z07:00"
	_TXCONTEXT_SIZE      = 256
	_TX_CLEANUP_AFTER    = -5 * time.Minute
)

type TxStatus uint32

const (
	TX_INUSE TxStatus = 1 << iota
	TX_EXPIRED
	TX_RELEASED
	TX_PROGRESS
)

type TranContext struct {
	txId                string
	txTimeout           time.Duration
	kvTimeout           time.Duration
	txDurabilityTimeout time.Duration
	txDurabilityLevel   datastore.DurabilityLevel
	txIsolationLevel    datastore.IsolationLevel
	txScanConsistency   datastore.ScanConsistency
	atrCollection       string
	numAtrs             int
	txData              []byte
	txImplicit          bool
	txStatus            TxStatus
	txLastStmtNum       int64
	mutex               sync.RWMutex
	lastUse             time.Time
	startTime           time.Time
	expiryTime          time.Time
	uses                int32
	txMutations         interface{}
	memoryQuota         uint64
	sequences           map[string]int64
	users               string // users that started the transaction; set once at creation
}

func NewTxContext(txImplicit bool, txData []byte, txTimeout, txDurabilityTimeout, kvTimeout time.Duration,
	txDurabilityLevel datastore.DurabilityLevel, txIsolationLevel datastore.IsolationLevel,
	txScanConsistency datastore.ScanConsistency, atrCollection string, numAtrs int, memoryQuota uint64,
	users string) *TranContext {

	rv := &TranContext{txTimeout: txTimeout,
		kvTimeout:           kvTimeout,
		txDurabilityTimeout: txDurabilityTimeout,
		txDurabilityLevel:   txDurabilityLevel,
		txIsolationLevel:    txIsolationLevel,
		txScanConsistency:   txScanConsistency,
		txImplicit:          txImplicit,
		txData:              txData,
		atrCollection:       atrCollection,
		numAtrs:             numAtrs,
		memoryQuota:         memoryQuota,
		users:               users,
	}

	return rv
}

// UsersKey returns the users a request is authenticated as, sorted and joined, so that two requests
// made as the same users get the same key whatever order their credentials came in. The separator is
// NUL, which cannot occur in a user name (external user names, unlike local ones, may contain commas).
// Credentials that fail to authenticate give no users, so their key is empty; HTTP requests with such
// credentials are refused before they reach a transaction.
func UsersKey(creds *auth.Credentials) string {
	users := datastore.CredsArray(creds)
	if len(users) > 1 {
		users = append([]string(nil), users...)
		sort.Strings(users)
	}
	return strings.Join(users, "\x00")
}

// Users returns the key (see UsersKey) of the users that started the transaction.
func (this *TranContext) Users() string {
	return this.users
}

func (this *TranContext) TxId() string {
	return this.txId
}

func (this *TranContext) SetTxId(txId string, txTimeout time.Duration) {
	this.mutex.Lock()
	defer this.mutex.Unlock()
	this.txId = txId
	this.startTime = time.Now()
	this.expiryTime = this.startTime.Add(txTimeout)
}

func IsBitOn(txStatus, bit TxStatus) bool {
	return (txStatus & bit) != 0
}

func (this *TranContext) TxTimeout() time.Duration {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.txTimeout
}

func (this *TranContext) TxStartTime() time.Time {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.startTime
}

func (this *TranContext) TxValid() errors.Error {
	this.mutex.Lock()
	defer this.mutex.Unlock()
	if this.txStatus&TX_RELEASED != 0 {
		return errors.NewTransactionReleased()
	} else if this.txExpired() {
		return errors.NewTransactionExpired(nil)
	}
	return nil
}

func (this *TranContext) TxExpired() bool {
	this.mutex.Lock()
	defer this.mutex.Unlock()
	return this.txExpired()
}

func (this *TranContext) txExpired() bool {
	if this.txId == "" {
		return false
	} else if this.txStatus&TX_EXPIRED != 0 {
		return true
	} else if time.Now().After(this.expiryTime) {
		this.txStatus |= TX_EXPIRED
		return true
	} else {
		return false
	}
}

func (this *TranContext) TxTimeRemaining() time.Duration {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.expiryTime.Sub(time.Now())
}

func (this *TranContext) SetTxExpiry() {
	this.mutex.Lock()
	defer this.mutex.Unlock()
	this.expiryTime = time.Now()
	this.txStatus |= TX_EXPIRED
}

func (this *TranContext) TxData() []byte {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.txData
}

func (this *TranContext) KvTimeout() time.Duration {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.kvTimeout
}

func (this *TranContext) TxDurabilityTimeout() time.Duration {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.txDurabilityTimeout
}

func (this *TranContext) TxDurabilityLevel() datastore.DurabilityLevel {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.txDurabilityLevel
}

func (this *TranContext) SetTxIsolationLevel(isolationLevel datastore.IsolationLevel) {
	this.mutex.Lock()
	defer this.mutex.Unlock()
	this.txIsolationLevel = isolationLevel
}

func (this *TranContext) TxIsolationLevel() datastore.IsolationLevel {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.txIsolationLevel
}

func (this *TranContext) TxScanConsistency() datastore.ScanConsistency {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.txScanConsistency
}

func (this *TranContext) AtrCollection() string {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.atrCollection
}

func (this *TranContext) NumAtrs() int {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.numAtrs
}

func (this *TranContext) SetTxImplicit(b bool) {
	this.mutex.Lock()
	defer this.mutex.Unlock()
	this.txImplicit = b
}

func (this *TranContext) TxImplicit() bool {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.txImplicit
}

func (this *TranContext) TxStatus() string {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	if this.TxExpired() {
		return "Expired"
	} else if this.txStatus&TX_INUSE != 0 {
		return "Inuse"
	} else {
		return "Idle"
	}
}

func (this *TranContext) SetTxStatus(bits TxStatus) {
	this.mutex.Lock()
	defer this.mutex.Unlock()
	this.txStatus |= bits

}

func (this *TranContext) TxInUse() bool {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.txStatus&TX_INUSE != 0
}

func (this *TranContext) SetTxProgress(b bool) bool {
	this.mutex.Lock()
	defer this.mutex.Unlock()
	if b {
		if this.txStatus&TX_PROGRESS != 0 {
			return false
		}
		this.txStatus |= TX_PROGRESS
	} else {
		this.txStatus &^= TX_PROGRESS
	}
	return true
}

func (this *TranContext) TxProgress() bool {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.txStatus&TX_PROGRESS != 0
}

func (this *TranContext) SetTxInUse(inuse bool) errors.Error {
	this.mutex.Lock()
	defer this.mutex.Unlock()
	if !inuse {
		if this.txStatus&TX_INUSE != 0 {
			this.txStatus &^= TX_INUSE
		}
	} else if this.txStatus&TX_EXPIRED != 0 || time.Now().After(this.expiryTime) {
		return errors.NewTransactionExpired(nil)
	} else if this.txStatus&TX_INUSE != 0 {
		return errors.NewTransactionInuse()
	} else {
		this.txStatus |= TX_INUSE
	}
	return nil
}

func (this *TranContext) SetTxLastStmtNum(snum int64) {
	this.mutex.Lock()
	defer this.mutex.Unlock()
	this.txLastStmtNum = snum
}

func (this *TranContext) TxLastStmtNum() int64 {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.txLastStmtNum
}

func (this *TranContext) TxMutations() interface{} {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	return this.txMutations

}

func (this *TranContext) SetTxMutations(txMutations interface{}) {
	this.mutex.Lock()
	defer this.mutex.Unlock()
	this.txMutations = txMutations
}

func (this *TranContext) MemoryQuota() uint64 {
	return uint64(this.memoryQuota)
}

func (this *TranContext) Sequence(name string) (int64, bool) {
	this.mutex.Lock()
	defer this.mutex.Unlock()
	if this.sequences == nil {
		return 0, false
	}
	num, ok := this.sequences[name]
	return num, ok
}

func (this *TranContext) SetSequence(name string, val int64) {
	this.mutex.Lock()
	defer this.mutex.Unlock()
	if this.sequences == nil {
		this.sequences = make(map[string]int64)
	}
	this.sequences[name] = val
}

func (this *TranContext) Content(r map[string]interface{}, includeMutations bool) {
	r["id"] = this.txId
	r["timeout"] = util.OutputDuration(this.txTimeout)
	if this.kvTimeout > 0 {
		r["kvTimeout"] = util.OutputDuration(this.kvTimeout)
	}
	if this.txDurabilityTimeout > 0 {
		r["durabilityTimeout"] = util.OutputDuration(this.txDurabilityTimeout)
	}
	r["durabilityLevel"] = datastore.DurabilityLevelToName(this.txDurabilityLevel)
	r["isolationLevel"] = datastore.IsolationLevelToName(this.txIsolationLevel)
	r["scanConsistency"] = this.txScanConsistency
	if this.atrCollection != "" {
		r["atrCollection"] = this.atrCollection
	}
	if this.numAtrs > 0 {
		r["numAtrs"] = this.numAtrs
	}
	if this.txImplicit {
		r["implicit"] = this.txImplicit
	}
	if this.txLastStmtNum > 0 {
		r["lastStmtNum"] = this.txLastStmtNum
	}
	r["lastUse"] = this.lastUse.Format(_DEFAULT_DATE_FORMAT)
	r["expiryTime"] = this.expiryTime.Format(_DEFAULT_DATE_FORMAT)
	r["uses"] = this.uses
	r["status"] = this.txStatus
	if this.memoryQuota > 0 {
		r["memoryQuota"] = this.memoryQuota
	}
	if this.sequences != nil {
		r["sequences"] = this.sequences
	}

	usedMemory := int64(_TXCONTEXT_SIZE+len(this.txData)+len(this.AtrCollection())) + this.mutationsContent(r, includeMutations)

	if usedMemory > 0 {
		r["usedMemory"] = usedMemory
	}

	if len(this.txData) > 0 {
		var drv map[string]interface{}
		if err := json.Unmarshal(this.txData, &drv); err == nil {
			r["data"] = drv
		}
	}
}

// holds the lock while using the mutations: commit and rollback unset them before recycling them,
// and so wait for this to finish
func (this *TranContext) mutationsContent(r map[string]interface{}, includeMutations bool) (usedMemory int64) {
	this.mutex.RLock()
	defer this.mutex.RUnlock()
	txMutations := this.txMutations
	if txMutations == nil {
		return
	}
	if tranMemory, ok := txMutations.(datastore.TransactionMemory); ok {
		usedMemory = tranMemory.TransactionUsedMemory()
	}
	if includeMutations {
		// marshall & unmarshal to ensure only simple types are present in the output
		b, err := json.Marshal(txMutations)
		if err == nil {
			m := make(map[string]interface{})
			err = json.Unmarshal(b, &m)
			if err == nil {
				r["mutations"] = m
			}
		}
	}
	return
}
