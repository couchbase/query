//  Copyright 2017-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package audit

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/couchbase/clog"
	mcc "github.com/couchbase/gomemcached/client"
	adt "github.com/couchbase/goutils/go-cbaudit"
	"github.com/couchbase/query/accounting"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/util"
)

// We keep counters for four things. All of these counters are available from the /admin/stats API.
//
// 1. The total number of potentially auditable requests sent to the query engine. (AUDIT_REQUESTS_TOTAL)
// 2. The number of potentially auditable requests that cause no audit action to be taken. (AUDIT_REQUESTS_FILTERED)
// 3. The total number of audit records sent to the server. (AUDIT_ACTIONS)
// 4. The total number of audit records sent to the server that failed. (AUDIT_ACTIONS_FAILED)
//
// Note that AUDIT_ACTIONS can be higher than (AUDIT_REQUESTS_TOTAL - AUDIT_REQUESTS_FILTERED) because
// some requests cause more than one audit record to be emitted. In particular, requests
// with multiple RBAC credentails cause one record to be emitted for each record.
// Also, AUDIT_ACTIONS can be lower than (AUDIT_REQUESTS_TOTAL - AUDIT_REQUESTS_FILTERED) because records
// in the output queue that have not been sent the server yet, are not counted against AUDIT_ACTIONS.

type Auditable interface {
	// Standard fields used for all audit records.
	EventGenericFields() adt.GenericFields

	// Address from which the request originated.
	EventRemoteAddress() string

	// Address which accepted the request.
	EventLocalAddress() string

	// success/fatal/stopped/etc.
	EventStatus() string

	// The N1QL statement executed.
	EventStatement() string

	// The errors returned if any
	EventErrorMessage() []errors.Error

	// The query context used to formalize collections
	EventQueryContext() string

	// Transaction Id
	EventTxId() string

	// Statement id.
	EventId() string

	// Event type. eg. "SELECT", "DELETE", "PREPARE"
	EventType() string

	// User ids submitted with request. eg. ["kirk", "spock"]
	EventUsers() []string

	// The User-Agent string from the request. This is used to identify the type of client
	// that sent the request (SDK, QWB, CBQ, ...)
	UserAgent() string

	// Event server name.
	EventNodeName() string

	// Query parameters.
	EventNamedArgs() map[string]interface{}
	EventPositionalArgs() []interface{}

	// From client_context_id input parameter.
	// Useful for separating system-generated queries from user-issued queries.
	ClientContextId() string

	IsAdHoc() bool
	PreparedId() string

	// Metrics
	ElapsedTime() float64
	ExecutionTime() float64
	TransactionElapsedTime() float64
	TransactionRemainingTime() string
	EventResultCount() int
	EventResultSize() int
	MutationCount() uint64
	SortCount() uint64
	EventErrorCount() int
	EventWarningCount() int
}

type ApiAuditFields struct {
	GenericFields  adt.GenericFields
	RemoteAddress  string
	LocalAddress   string
	EventTypeId    uint32
	Users          []string
	HttpMethod     string
	HttpResultCode int
	ErrorCode      int
	ErrorMessage   string

	Stat    string
	Name    string
	Request string
	Cluster string
	Node    string
	Values  interface{}
	Body    interface{}
}

// An auditor is a component that can accept an audit record for processing.
// We create a formal interface, so we can have two Auditors: the regular one that
// talks to the audit daemon, and a mock that just stores audit records for testing.
// The mock is over in the test file.
type Auditor interface {
	auditInfo() *datastore.AuditInfo
	setAuditInfo(info *datastore.AuditInfo)

	submit(entry auditQueueEntry)
}

type standardAuditor struct {
	auditService     *adt.AuditSvc
	auditRecordQueue chan auditQueueEntry

	auditInfoLock sync.RWMutex // get read or write lock before modifying reference to
	info          *datastore.AuditInfo
}

type auditQueueEntry struct {
	eventId          uint32
	isQueryType      bool
	queryAuditRecord *n1qlAuditEvent
	record           auditRecord // any other record
}

// an audit record other than a statement's, described in the log if it can't be sent
type auditRecord interface {
	describe() string
}

func (sa *standardAuditor) auditInfo() *datastore.AuditInfo {
	sa.auditInfoLock.RLock()
	ret := sa.info
	sa.auditInfoLock.RUnlock()
	return ret
}

func (sa *standardAuditor) setAuditInfo(info *datastore.AuditInfo) {
	sa.auditInfoLock.Lock()
	sa.info = info
	sa.auditInfoLock.Unlock()
}

func eventIsDisabled(au *datastore.AuditInfo, eventId uint32) bool {
	// No real event number?
	if eventId == API_DO_NOT_AUDIT {
		return true
	}

	return au.EventDisabled[eventId]
}

func (sa *standardAuditor) submit(entry auditQueueEntry) {
	// Put the audit entry on the queue for processing.
	// If the queue is full, block until it clears.
	sa.auditRecordQueue <- entry
}

var _AUDITOR Auditor

func loggerFunc(level string, format string, args ...interface{}) string {
	l := logging.NONE
	if strings.HasPrefix(format, "audit:") || strings.HasPrefix(format, "Auditing:") {
		l = logging.INFO
	} else {
		var ok bool
		l, ok, _ = logging.ParseLevel(level)
		if !ok {
			l = logging.NONE
		}
	}
	return logging.Stringf(l, format, args...)
}

// numServicers is the number of worker threads we expect to see
// accessing the audit functionality. It is NOT the number of worker threads
// the audit system itself has.
func StartAuditService(server string, numServicers int) {
	// No support for auditing?
	// Set auditor to NIL for no auditing work at all.
	if !VERSION_SUPPORTS_AUDIT {
		_AUDITOR = nil
		return
	}

	clog.SetLoggerCallback(loggerFunc)

	var err error
	service, err := adt.NewAuditSvc(server)
	if err != nil {
		logging.Errorf("Audit service not started: %v", util.TextWithoutURLUserInfo(err.Error(), server))
		return
	}
	auditor := &standardAuditor{}
	auditor.auditService = service

	ds := datastore.GetDatastore()
	if ds == nil {
		logging.Errorf("Audit service not started: no data store available")
		return
	}

	// Fetch initial audit settings now. These will be refreshed periodically
	// by the auditSettings worker.
	auditInfo, err := ds.AuditInfo()
	if err != nil {
		logging.Errorf("Audit service not started: audit settings not available: %v", err)
		return
	}
	auditor.info = auditInfo
	ds.EnableStorageAudit(auditInfo.AuditEnabled)

	// The queue should be of finite length, but ample,
	// to smooth out any bumps in service. The servicers
	// should be able to leave an audit entry and continue
	// unimpeded, with high probability.
	auditor.auditRecordQueue = make(chan auditQueueEntry, numServicers*25)

	for i := 1; i <= util.NumCPU(); i++ {
		go auditWorker(auditor, i)
	}

	go auditSettingsWorker(auditor, 1)

	_AUDITOR = auditor
}

func auditSettingsWorker(auditor *standardAuditor, num int) {
	// If this audit worker panics, start up a replacement.
	defer func() {
		r := recover()
		if r != nil {
			logging.Errorf("Audit settings worker %d: Panic: %v. Starting a replacement.", num, r)
			go auditSettingsWorker(auditor, num+1)
		}
	}()
	logging.Infof("Starting audit settings worker %d.", num)

	auditInfo := auditor.auditInfo()
	curUid := auditInfo.Uid
	ds := datastore.GetDatastore()

	for {
		time.Sleep(time.Second * 1)

		f := func(uid string) error {
			if uid == curUid {
				// No change. Do nothing.
				return nil
			}
			auditInfo, err := ds.AuditInfo()
			if err != nil {
				return fmt.Errorf("Audit update handler function %d: Unable to get audit settings: %v", num, err)
			}
			if curUid != auditInfo.Uid {
				logging.Infof("Audit update handler function %d: Got updated audit settings: %+v", num,
					stringifyauditInfo(*auditInfo))
				change := n1qlConfigurationChangeEvent{
					Timestamp:  time.Now().Format("2006-01-02T15:04:05.000Z07:00"),
					RealUserid: adt.RealUserId{Domain: "local", Username: "@cbq-engine"},
					Uuid:       auditInfo.Uid,
				}

				e := auditor.auditService.Write(28703, &change)
				if e != nil {
					return fmt.Errorf("Audit settings worker %d: Unable to send configuration change message: %v", num, e)
				}
				logging.Infof("Audit update handler function %d: wrote config change message.", num)

				curUid = auditInfo.Uid
				auditor.setAuditInfo(auditInfo)
				ds.EnableStorageAudit(auditInfo.AuditEnabled)
			}
			return nil
		}

		logging.Infof("Starting audit update stream")
		err := ds.ProcessAuditUpdateStream(f)
		if err != nil {
			logging.Errorf("Audit update stream failed: %v", err)
		} else {
			logging.Infof("Audit update stream terminated normally.")
		}
	}
}

func auditWorker(auditor *standardAuditor, num int) {
	// If this audit worker panics, start up a replacement.
	defer func() {
		r := recover()
		if r != nil {
			logging.Errorf("Audit worker %d: Panic: %v. Starting a replacement.", num, r)
			go auditWorker(auditor, num+1)
		}
	}()
	logging.Infof("Starting audit worker %d", num)

	var client *mcc.Client // The audit worker holds on to one client.
	var err error

	// Main processing loop
	for {
		entry := <-auditor.auditRecordQueue

		// Dispose of an unhealthy client.
		if client != nil && !client.IsHealthy() {
			err = client.Close()
			if err != nil {
				logging.Warnf("Audit worker %d: closing unhealthy client produced error: %v", err)
			}
			client = nil
		}

		// Refresh the client if necessary.
		for client == nil {
			client, err = auditor.auditService.GetNonPoolClient()
			if err != nil {
				logging.Errorf("Audit worker %d: unable to get connection: %v. Will sleep and retry.", num, err)
				time.Sleep(time.Second * 2)
			}
		}

		// Send the audit record using the client.
		accounting.UpdateCounter(accounting.AUDIT_ACTIONS)
		if entry.isQueryType {
			err = auditor.auditService.WriteUsingNonPoolClient(client, entry.eventId, *entry.queryAuditRecord)
			if err != nil {
				accounting.UpdateCounter(accounting.AUDIT_ACTIONS_FAILED)
				logging.Errorf("Audit worker %d: unable to send audit record %+v to audit daemon: %v", num,
					stringifyQueryAR(*entry.queryAuditRecord), err)
			}
		} else {
			err = auditor.auditService.WriteUsingNonPoolClient(client, entry.eventId, entry.record)
			if err != nil {
				accounting.UpdateCounter(accounting.AUDIT_ACTIONS_FAILED)
				logging.Errorf("Audit worker %d: unable to send audit record %+v to audit daemon: %v", num,
					entry.record.describe(), err)
			}
		}
	}
}

func stringifyauditInfo(entry datastore.AuditInfo) string {
	str := fmt.Sprintf("AuditEnabled: %v ", entry.AuditEnabled)
	str += fmt.Sprintf("EventDisabled: %v ", entry.EventDisabled)
	str += fmt.Sprintf("UserAllowlisted: <ud>%v</ud> ", entry.UserAllowlisted)
	str += fmt.Sprintf("Uid: <ud>%v</ud> ", entry.Uid)
	return str
}

func stringifyQueryAR(entry n1qlAuditEvent) string {

	str := fmt.Sprintf("RequestID: <ud>%v</ud> ", entry.RequestId)
	str += fmt.Sprintf("Statement: <ud>%v</ud> ", entry.Statement)
	str += fmt.Sprintf("QueryContext: <ud>%v</ud> ", entry.QueryContext)
	str += fmt.Sprintf("NamedArgs: %v ", entry.NamedArgs)
	str += fmt.Sprintf("PositionalArgs: %v ", entry.PositionalArgs)
	str += fmt.Sprintf("ClientContextId: <ud>%v</ud> ", entry.ClientContextId)
	str += fmt.Sprintf("TxId: <ud>%v</ud> ", entry.TxId)
	str += fmt.Sprintf("IsAdHoc: %v ", entry.IsAdHoc)
	str += fmt.Sprintf("PreparedId: %v ", entry.PreparedId)
	str += fmt.Sprintf("UserAgent: %v ", entry.UserAgent)
	str += fmt.Sprintf("Node: %v ", entry.Node)
	str += fmt.Sprintf("Status: %v ", entry.Status)
	str += fmt.Sprintf("Metrics: %v ", entry.Metrics)
	return str

}

func stringifyAPIAR(entry n1qlAuditApiRequestEvent) string {

	str := fmt.Sprintf("HttpMethod: %v ", entry.HttpMethod)
	str += fmt.Sprintf("HttpResultCode: %v ", entry.HttpResultCode)
	str += fmt.Sprintf("ErrorCode: %v ", entry.ErrorCode)
	str += fmt.Sprintf("ErrorMessage: %v ", entry.ErrorMessage)
	str += fmt.Sprintf("Stat: %v ", entry.Stat)
	str += fmt.Sprintf("Name: <ud>%v</ud> ", entry.Name)
	str += fmt.Sprintf("Request: <ud>%v</ud> ", entry.Request)
	str += fmt.Sprintf("Cluster: %v ", entry.Cluster)
	str += fmt.Sprintf("Node: %v ", entry.Node)
	str += fmt.Sprintf("Values: <ud>%v</ud> ", entry.Values)
	str += fmt.Sprintf("Body: <ud>%v</ud> ", entry.Body)

	return str
}

func stringifyCancelAR(entry n1qlCancelRequestEvent) string {
	str := fmt.Sprintf("RequestID: <ud>%v</ud> ", entry.RequestId)
	str += fmt.Sprintf("CancelledRequestID: <ud>%v</ud> ", entry.CancelledRequestId)
	str += fmt.Sprintf("Node: %v ", entry.Node)
	return str
}

func (this *n1qlAuditApiRequestEvent) describe() string {
	return stringifyAPIAR(*this)
}

func (this *n1qlCancelRequestEvent) describe() string {
	return stringifyCancelAR(*this)
}

// the ...INDEX... events are there for completeness as they are used internally and not currently audited
const (
	API_DO_NOT_AUDIT                     = 0
	API_STMT_SELECT                      = 28672
	API_STMT_EXPLAIN                     = 28673
	API_STMT_PREPARE                     = 28674
	API_STMT_INFER                       = 28675
	API_STMT_INSERT                      = 28676
	API_STMT_UPSERT                      = 28677
	API_STMT_DELETE                      = 28678
	API_STMT_UPDATE                      = 28679
	API_STMT_MERGE                       = 28680
	API_STMT_CREATE_INDEX                = 28681
	API_STMT_DROP_INDEX                  = 28682
	API_STMT_ALTER_INDEX                 = 28683
	API_STMT_BUILD_INDEX                 = 28684
	API_STMT_GRANT_ROLE                  = 28685
	API_STMT_REVOKE_ROLE                 = 28686
	API_UNKNOWN                          = 28687
	API_STMT_CREATE_PRIMARY_INDEX        = 28688
	API_ADMIN_STATS                      = 28689
	API_ADMIN_VITALS                     = 28690
	API_ADMIN_PREPAREDS                  = 28691
	API_ADMIN_ACTIVE_REQUESTS            = 28692
	API_ADMIN_INDEXES_PREPAREDS          = 28693
	API_ADMIN_INDEXES_ACTIVE_REQUESTS    = 28694
	API_ADMIN_INDEXES_COMPLETED_REQUESTS = 28695
	API_ADMIN_PING                       = 28697
	API_ADMIN_CONFIG                     = 28698
	API_ADMIN_SSL_CERT                   = 28699
	API_ADMIN_SETTINGS                   = 28700
	API_ADMIN_CLUSTERS                   = 28701
	API_ADMIN_COMPLETED_REQUESTS         = 28702
	API_ADMIN_FUNCTIONS                  = 28704
	API_ADMIN_INDEXES_FUNCTIONS          = 28705
	API_STMT_CREATE_FUNCTION             = 28706
	API_STMT_DROP_FUNCTION               = 28707
	API_STMT_EXECUTE_FUNCTION            = 28708
	API_ADMIN_TASKS                      = 28709
	API_ADMIN_INDEXES_TASKS              = 28710
	API_ADMIN_DICTIONARY                 = 28711
	API_ADMIN_INDEXES_DICTIONARY         = 28712
	API_STMT_CREATE_SCOPE                = 28713
	API_STMT_DROP_SCOPE                  = 28714
	API_STMT_CREATE_COLLECTION           = 28715
	API_STMT_DROP_COLLECTION             = 28716
	API_STMT_FLUSH_COLLECTION            = 28717
	API_STMT_UPDATE_STATISTICS           = 28718
	API_STMT_ADVISE                      = 28719
	API_STMT_START_TRANSACTION           = 28720
	API_STMT_COMMIT                      = 28721
	API_STMT_ROLLBACK                    = 28722
	API_STMT_ROLLBACK_SAVEPOINT          = 28723
	API_STMT_SET_TRANSACTION_ISOLATION   = 28724
	API_STMT_SAVEPOINT                   = 28725
	API_ADMIN_TRANSACTIONS               = 28726
	API_ADMIN_INDEXES_TRANSACTIONS       = 28727
	API_ADMIN_BACKUP                     = 28728
	API_ADMIN_SHUTDOWN                   = 28729
	API_ADMIN_GC                         = 28730
	API_ADMIN_FFDC                       = 28731
	API_ADMIN_STREAM_LOG                 = 28732
	API_ADMIN_SEQUENCES                  = 28733
	API_STMT_CREATE_SEQUENCE             = 28734
	API_STMT_ALTER_SEQUENCE              = 28735
	API_STMT_DROP_SEQUENCE               = 28736
	API_ADMIN_MIGRATION                  = 28737
	API_STMT_CREATE_USER                 = 28738
	API_STMT_ALTER_USER                  = 28739
	API_STMT_DROP_USER                   = 28740
	API_STMT_CREATE_BUCKET               = 28741
	API_STMT_ALTER_BUCKET                = 28742
	API_STMT_DROP_BUCKET                 = 28743
	API_ADMIN_NATURAL_CHATS              = 28744
	API_STMT_ALTER_COLLECTION            = 28745
	API_STMT_CREATE_CATALOG              = 28746
	API_STMT_ALTER_CATALOG               = 28747
	API_STMT_DROP_CATALOG                = 28748
	API_STMT_CREATE_CREDENTIALSTORE      = 28749
	API_STMT_ALTER_CREDENTIALSTORE       = 28750
	API_STMT_DROP_CREDENTIALSTORE        = 28751
	API_ADMIN_CATALOGS                   = 28752
	API_CANCEL_ACTIVE_REQUEST            = 28753
	API_STMT_CREATE_GROUP                = 28754
	API_STMT_ALTER_GROUP                 = 28755
	API_STMT_DROP_GROUP                  = 28756
)

// Event types are described in /query/etc/audit_descriptor.json
var _EVENT_TYPE_MAP = map[string]uint32{
	"SELECT":                    API_STMT_SELECT,
	"EXPLAIN":                   API_STMT_EXPLAIN,
	"PREPARE":                   API_STMT_PREPARE,
	"INFER":                     API_STMT_INFER,
	"INSERT":                    API_STMT_INSERT,
	"UPSERT":                    API_STMT_UPSERT,
	"DELETE":                    API_STMT_DELETE,
	"UPDATE":                    API_STMT_UPDATE,
	"MERGE":                     API_STMT_MERGE,
	"CREATE_INDEX":              API_STMT_CREATE_INDEX,
	"DROP_INDEX":                API_STMT_DROP_INDEX,
	"ALTER_INDEX":               API_STMT_ALTER_INDEX,
	"BUILD_INDEX":               API_STMT_BUILD_INDEX,
	"GRANT_ROLE":                API_STMT_GRANT_ROLE,
	"REVOKE_ROLE":               API_STMT_REVOKE_ROLE,
	"CREATE_PRIMARY_INDEX":      API_STMT_CREATE_PRIMARY_INDEX,
	"CREATE_FUNCTION":           API_STMT_CREATE_FUNCTION,
	"DROP_FUNCTION":             API_STMT_DROP_FUNCTION,
	"EXECUTE_FUNCTION":          API_STMT_EXECUTE_FUNCTION,
	"CREATE_SCOPE":              API_STMT_CREATE_SCOPE,
	"DROP_SCOPE":                API_STMT_DROP_SCOPE,
	"CREATE_COLLECTION":         API_STMT_CREATE_COLLECTION,
	"DROP_COLLECTION":           API_STMT_DROP_COLLECTION,
	"FLUSH_COLLECTION":          API_STMT_FLUSH_COLLECTION,
	"UPDATE_STATISTICS":         API_STMT_UPDATE_STATISTICS,
	"ADVISE":                    API_STMT_ADVISE,
	"START_TRANSACTION":         API_STMT_START_TRANSACTION,
	"COMMIT":                    API_STMT_COMMIT,
	"ROLLBACK":                  API_STMT_ROLLBACK,
	"ROLLBACK_SAVEPOINT":        API_STMT_ROLLBACK_SAVEPOINT,
	"SET_TRANSACTION_ISOLATION": API_STMT_SET_TRANSACTION_ISOLATION,
	"SAVEPOINT":                 API_STMT_SAVEPOINT,
	"CREATE_SEQUENCE":           API_STMT_CREATE_SEQUENCE,
	"ALTER_SEQUENCE":            API_STMT_ALTER_SEQUENCE,
	"DROP_SEQUENCE":             API_STMT_DROP_SEQUENCE,
	"CREATE_USER":               API_STMT_CREATE_USER,
	"ALTER_USER":                API_STMT_ALTER_USER,
	"DROP_USER":                 API_STMT_DROP_USER,
	"CREATE_GROUP":              API_STMT_CREATE_GROUP,
	"ALTER_GROUP":               API_STMT_ALTER_GROUP,
	"DROP_GROUP":                API_STMT_DROP_GROUP,
	"CREATE_BUCKET":             API_STMT_CREATE_BUCKET,
	"ALTER_BUCKET":              API_STMT_ALTER_BUCKET,
	"DROP_BUCKET":               API_STMT_DROP_BUCKET,
	"ADMIN_NATURAL_CHATS":       API_ADMIN_NATURAL_CHATS,
	"ALTER_COLLECTION":          API_STMT_ALTER_COLLECTION,
	"CREATE_CATALOG":            API_STMT_CREATE_CATALOG,
	"ALTER_CATALOG":             API_STMT_ALTER_CATALOG,
	"DROP_CATALOG":              API_STMT_DROP_CATALOG,
	"CREATE_CREDENTIALSTORE":    API_STMT_CREATE_CREDENTIALSTORE,
	"ALTER_CREDENTIALSTORE":     API_STMT_ALTER_CREDENTIALSTORE,
	"DROP_CREDENTIALSTORE":      API_STMT_DROP_CREDENTIALSTORE,
}

func Submit(event Auditable) {
	if _AUDITOR == nil {
		return // Nothing configured. Nothing to be done.
	}
	accounting.UpdateCounter(accounting.AUDIT_REQUESTS_TOTAL)

	auditInfo := _AUDITOR.auditInfo()
	if auditInfo == nil {
		logging.Errorf("Unable to audit. Audit specification is not available.")
		accounting.UpdateCounter(accounting.AUDIT_REQUESTS_FILTERED)
		return
	}

	if !auditInfo.AuditEnabled {
		accounting.UpdateCounter(accounting.AUDIT_REQUESTS_FILTERED)
		return
	}

	eventType := event.EventType()
	eventTypeId := _EVENT_TYPE_MAP[eventType]

	// Handle unrecognized events.
	if eventTypeId == 0 {
		eventTypeId = API_UNKNOWN
	}

	if eventIsDisabled(auditInfo, eventTypeId) {
		accounting.UpdateCounter(accounting.AUDIT_REQUESTS_FILTERED)
		return
	}

	// We build the audit record from the request in the main thread
	// because the request will be destroyed soon after the call to Submit(),
	// and we don't want to cause a race condition.
	auditEntries := buildAuditEntries(eventTypeId, event, auditInfo)
	submitAuditEntries(auditEntries)
}

func submitAuditEntries(entries []auditQueueEntry) {
	for _, entry := range entries {
		_AUDITOR.submit(entry)
	}
}

// Returns the audit specification if events of type eventTypeId are audited, otherwise nil
func auditInfoFor(eventTypeId uint32) *datastore.AuditInfo {
	if _AUDITOR == nil {
		return nil // Nothing configured. Nothing to be done.
	}
	accounting.UpdateCounter(accounting.AUDIT_REQUESTS_TOTAL)

	auditInfo := _AUDITOR.auditInfo()
	if auditInfo == nil {
		logging.Errorf("Unable to audit. Audit specification is not available.")
		accounting.UpdateCounter(accounting.AUDIT_REQUESTS_FILTERED)
		return nil
	}

	if !auditInfo.AuditEnabled || eventIsDisabled(auditInfo, eventTypeId) {
		accounting.UpdateCounter(accounting.AUDIT_REQUESTS_FILTERED)
		return nil
	}
	return auditInfo
}

func SubmitApiRequest(event *ApiAuditFields) {
	auditInfo := auditInfoFor(event.EventTypeId)
	if auditInfo == nil {
		return
	}

	// We build the audit entry from the request in the main thread
	// because the request will be destroyed soon after the call to SubmitApiRequest(),
	// and we don't want to cause a race condition.
	auditEntries := buildApiRequestAuditEntries(event.EventTypeId, event, auditInfo)
	submitAuditEntries(auditEntries)
}

// RequestCancelFields describes the active requests cancelled by a DELETE on system:active_requests, or by a
// DELETE on /admin/active_requests
type RequestCancelFields struct {
	Users         []string           // the users who sent the DELETE, who cancelled the requests
	RemoteAddress string             // the address the DELETE came from
	UserAgent     string             // the User-Agent of the DELETE
	RequestId     string             // the request id of the DELETE statement, none for a REST DELETE
	Cancelled     []CancelledRequest // the requests cancelled
}

type CancelledRequest struct {
	RequestId string // the request id of the cancelled request
	Node      string // the node the cancelled request ran on, "" if not part of a cluster
}

// SubmitRequestCancel audits the active requests cancelled by a DELETE, with a record for each.
// The statement or API event records the DELETE itself.
func SubmitRequestCancel(event *RequestCancelFields) {
	if len(event.Cancelled) == 0 {
		return
	}
	auditInfo := auditInfoFor(API_CANCEL_ACTIVE_REQUEST)
	if auditInfo == nil {
		return
	}
	submitAuditEntries(buildRequestCancelAuditEntries(event, auditInfo))
}

func parseAddress(addr string) *addressFields {
	if addr == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		logging.Errorf("Auditing: unable to parse host and port in \"%s\"", addr)
		return &addressFields{Ip: addr}
	}
	p, err := strconv.Atoi(port)
	if err != nil {
		logging.Errorf("Auditing: unable to parse port \"%s\" of address %s", port, addr)
		return &addressFields{Ip: addr}
	}
	return &addressFields{Ip: host, Port: p}
}

// Returns a list of audit entries, because each user credential submitted as part of
// the requests generates a separate audit record.
func buildAuditEntries(eventTypeId uint32, event Auditable, auditInfo *datastore.AuditInfo) []auditQueueEntry {
	// Grab the data from the event, so we don't query the duplicated data
	// multiple times.
	genericFields := event.EventGenericFields()
	remote := parseAddress(event.EventRemoteAddress())
	local := parseAddress(event.EventLocalAddress())
	requestId := event.EventId()
	statement := event.EventStatement()
	queryContext := event.EventQueryContext()
	namedArgs := event.EventNamedArgs()
	positionalArgs := event.EventPositionalArgs()
	clientContextId := event.ClientContextId()
	txId := event.EventTxId()
	isAdHoc := event.IsAdHoc()
	preparedId := event.PreparedId()
	userAgent := event.UserAgent()
	node := event.EventNodeName()
	status := event.EventStatus()
	metrics := &n1qlMetrics{
		ElapsedTime:   fmt.Sprintf("%v", event.ElapsedTime()),
		ExecutionTime: fmt.Sprintf("%v", event.ExecutionTime()),
		ResultCount:   event.EventResultCount(),
		ResultSize:    event.EventResultSize(),
		MutationCount: event.MutationCount(),
		SortCount:     event.SortCount(),
		ErrorCount:    event.EventErrorCount(),
		WarningCount:  event.EventWarningCount(),
	}
	if event.TransactionElapsedTime() > 0 {
		metrics.TransactionElapsedTime = fmt.Sprintf("%v", event.TransactionElapsedTime())
	}
	remTime := event.TransactionRemainingTime()
	if remTime != "" {
		metrics.TransactionRemainingTime = remTime
	}

	// No credentials at all? Generate one record.
	usernames := event.EventUsers()
	if len(usernames) == 0 {
		record := &n1qlAuditEvent{
			GenericFields:   genericFields,
			Remote:          remote,
			Local:           local,
			RequestId:       requestId,
			Statement:       statement,
			QueryContext:    queryContext,
			NamedArgs:       namedArgs,
			PositionalArgs:  positionalArgs,
			ClientContextId: clientContextId,
			TxId:            txId,
			IsAdHoc:         isAdHoc,
			PreparedId:      preparedId,
			UserAgent:       userAgent,
			Node:            node,
			Status:          status,
			Metrics:         metrics,
		}
		if status != "success" {
			finalErr := auditError(event.EventErrorMessage())
			if len(finalErr) > 0 {
				record.Errors = finalErr
			}
		}

		entry := auditQueueEntry{
			eventId:          eventTypeId,
			isQueryType:      true,
			queryAuditRecord: record,
		}
		return []auditQueueEntry{entry}
	}

	// Figure out which users to generate events for.
	auditableUsers := make([]datastore.UserInfo, 0, len(usernames))
	for _, username := range usernames {
		user := userInfoFromUsername(username)
		if !auditInfo.UserAllowlisted[user] {
			auditableUsers = append(auditableUsers, user)
		}
	}

	// Generate one record per user.
	entries := make([]auditQueueEntry, len(auditableUsers))
	for i, user := range auditableUsers {
		record := &n1qlAuditEvent{
			GenericFields:   genericFields,
			Remote:          remote,
			Local:           local,
			RequestId:       requestId,
			Statement:       statement,
			QueryContext:    queryContext,
			NamedArgs:       namedArgs,
			PositionalArgs:  positionalArgs,
			ClientContextId: clientContextId,
			TxId:            txId,
			IsAdHoc:         isAdHoc,
			PreparedId:      preparedId,
			UserAgent:       userAgent,
			Node:            node,
			Status:          status,
			Metrics:         metrics,
		}
		record.GenericFields.RealUserid.Domain = user.Domain
		record.GenericFields.RealUserid.Username = user.Name
		if status != "success" {
			finalErr := auditError(event.EventErrorMessage())
			if len(finalErr) > 0 {
				record.Errors = finalErr
			}
		}

		entries[i] = auditQueueEntry{
			eventId:          eventTypeId,
			isQueryType:      true,
			queryAuditRecord: record,
		}
	}
	return entries
}

var AUTH_ERRORS = map[errors.ErrorCode]bool{
	errors.E_ADMIN_CONNECTION:                   true,
	errors.E_ADMIN_AUTH:                         true,
	errors.E_ADMIN_SSL_NOT_ENABLED:              true,
	errors.E_ADMIN_CREDS:                        true,
	errors.E_DATASTORE_AUTHORIZATION:            true,
	errors.E_DATASTORE_UNABLE_TO_RETRIEVE_ROLES: true,
	errors.E_DATASTORE_INSUFFICIENT_CREDENTIALS: true,
	errors.E_CB_CONNECTION:                      true,
	errors.E_UNABLE_TO_INIT_CB_AUTH:             true,
	errors.E_CB_SECURITY_CONFIG_NOT_PROVIDED:    true,
	errors.E_SYSTEM_UNABLE_TO_RETRIEVE:          true,
	errors.E_SYSTEM_UNABLE_TO_UPDATE:            true,
	errors.W_SYSTEM_FILTERED_ROWS:               true,
	errors.E_USER_NOT_FOUND:                     true,
	errors.E_ROLE_REQUIRES_KEYSPACE:             true,
	errors.E_ROLE_TAKES_NO_KEYSPACE:             true,
	errors.E_ROLE_NOT_FOUND:                     true,
	errors.W_ROLE_ALREADY_PRESENT:               true,
	errors.W_ROLE_NOT_PRESENT:                   true,
	errors.W_USER_WITH_NO_ROLES:                 true,
	errors.E_NODE_INFO_ACCESS_ERR:               true}

func auditError(err []errors.Error) (finalErr []map[string]interface{}) {

	for _, err := range err {
		if ok := AUTH_ERRORS[err.Code()]; ok {
			finalErr = append(finalErr, map[string]interface{}{"code": err.Code(), "msg": err.Error()})
		}
	}
	return finalErr
}

func userInfoFromUsername(user string) datastore.UserInfo {
	domain := "local"
	userName := user
	// Handle non-local users, e.g. "external:dtrump"
	if strings.Contains(user, ":") {
		parts := strings.SplitN(user, ":", 2)
		domain = parts[0]
		userName = parts[1]
	}
	return datastore.UserInfo{Name: userName, Domain: domain}
}

// Returns a list of audit entries, because each user credential submitted as part of
// the requests generates a separate audit record.
func buildApiRequestAuditEntries(eventTypeId uint32, event *ApiAuditFields, auditInfo *datastore.AuditInfo) []auditQueueEntry {

	remote := parseAddress(event.RemoteAddress)
	local := parseAddress(event.LocalAddress)
	entries := make([]auditQueueEntry, 0, max(len(event.Users), 1))
	forEachAuditedUser(event.Users, auditInfo, func(user *datastore.UserInfo) {
		record := &n1qlAuditApiRequestEvent{
			GenericFields:  event.GenericFields,
			Remote:         remote,
			Local:          local,
			HttpMethod:     event.HttpMethod,
			HttpResultCode: event.HttpResultCode,
			ErrorCode:      event.ErrorCode,
			ErrorMessage:   event.ErrorMessage,
			Stat:           event.Stat,
			Name:           event.Name,
			Request:        event.Request,
			Values:         event.Values,
			Cluster:        event.Cluster,
			Node:           event.Node,
			Body:           event.Body,
		}
		if user != nil {
			record.GenericFields.RealUserid.Domain = user.Domain
			record.GenericFields.RealUserid.Username = user.Name
		}
		entries = append(entries, auditQueueEntry{eventId: eventTypeId, record: record})
	})
	return entries
}

// Calls f for each user an event is audited for: each of usernames that isn't allowlisted, or, with no
// usernames at all, once with nil, for a record without a user
func forEachAuditedUser(usernames []string, auditInfo *datastore.AuditInfo, f func(user *datastore.UserInfo)) {
	if len(usernames) == 0 {
		f(nil)
		return
	}
	for _, username := range usernames {
		user := userInfoFromUsername(username)
		if !auditInfo.UserAllowlisted[user] {
			f(&user)
		}
	}
}

// Returns a list of audit entries, one for each cancelled request and user who cancelled it
func buildRequestCancelAuditEntries(event *RequestCancelFields, auditInfo *datastore.AuditInfo) []auditQueueEntry {
	timestamp := time.Now().Format("2006-01-02T15:04:05.000Z07:00")
	remote := parseAddress(event.RemoteAddress)
	entries := make([]auditQueueEntry, 0, len(event.Cancelled)*max(len(event.Users), 1))
	forEachAuditedUser(event.Users, auditInfo, func(user *datastore.UserInfo) {
		for _, cancelled := range event.Cancelled {

			// node is mandatory: name a node that isn't part of a cluster as statement events do
			node := cancelled.Node
			if node == "" {
				node = "local_node"
			}
			record := &n1qlCancelRequestEvent{
				GenericFields:      adt.GenericFields{Timestamp: timestamp},
				Remote:             remote,
				RequestId:          event.RequestId,
				CancelledRequestId: cancelled.RequestId,
				Node:               node,
				UserAgent:          event.UserAgent,
			}
			if user != nil {
				record.GenericFields.RealUserid.Domain = user.Domain
				record.GenericFields.RealUserid.Username = user.Name
			}
			entries = append(entries, auditQueueEntry{eventId: API_CANCEL_ACTIVE_REQUEST, record: record})
		}
	})
	return entries
}

// If possible, use whatever field names are used elsewhere in the N1QL system.
// Follow whatever naming scheme (under_scores/camelCase/What.Ever) is standard for each field.
// If no standard exists for the field, use camelCase.
type n1qlAuditEvent struct {
	adt.GenericFields
	Remote *addressFields `json:"remote,omitempty"`
	Local  *addressFields `json:"local,omitempty"`

	RequestId       string                   `json:"requestId"`
	Statement       string                   `json:"statement"`
	Errors          []map[string]interface{} `json:"errors"`
	QueryContext    string                   `json:"queryContext,omitempty"`
	NamedArgs       map[string]interface{}   `json:"namedArgs,omitempty"`
	PositionalArgs  []interface{}            `json:"positionalArgs,omitempty"`
	ClientContextId string                   `json:"clientContextId,omitempty"`
	TxId            string                   `json:"txId,omitempty"`

	IsAdHoc    bool   `json:"isAdHoc"`
	PreparedId string `json:"preparedId,omitempty"`
	UserAgent  string `json:"userAgent"`
	Node       string `json:"node"`

	Status string `json:"status"`

	Metrics *n1qlMetrics `json:"metrics"`
}

type addressFields struct {
	Ip   string `json:"ip"`
	Port int    `json:"port,omitempty"`
}

type n1qlMetrics struct {
	ElapsedTime              string `json:"elapsedTime"`
	ExecutionTime            string `json:"executionTime"`
	TransactionElapsedTime   string `json:"transactionElapsedTime,omitempty"`
	TransactionRemainingTime string `json:"transactionRemainingTime,omitempty"`
	ResultCount              int    `json:"resultCount"`
	ResultSize               int    `json:"resultSize"`
	MutationCount            uint64 `json:"mutationCount,omitempty"`
	SortCount                uint64 `json:"sortCount,omitempty"`
	ErrorCount               int    `json:"errorCount,omitempty"`
	WarningCount             int    `json:"warningCount,omitempty"`
}

type n1qlAuditApiRequestEvent struct {
	adt.GenericFields
	Remote *addressFields `json:"remote,omitempty"`
	Local  *addressFields `json:"local,omitempty"`

	HttpMethod     string `json:"httpMethod"`
	HttpResultCode int    `json:"httpResultCode"`
	ErrorCode      int    `json:"errorCode,omitempty"`
	ErrorMessage   string `json:"errorMessage,omitempty"`

	Stat    string      `json:"stat,omitempty"`
	Name    string      `json:"name,omitempty"`
	Request string      `json:"request,omitempty"`
	Cluster string      `json:"cluster,omitempty"`
	Node    string      `json:"node,omitempty"`
	Values  interface{} `json:"values,omitempty"`
	Body    interface{} `json:"body,omitempty"`
}

type n1qlCancelRequestEvent struct {
	adt.GenericFields
	Remote *addressFields `json:"remote,omitempty"`

	RequestId          string `json:"requestId,omitempty"`
	CancelledRequestId string `json:"cancelledRequestId"`
	Node               string `json:"node"`
	UserAgent          string `json:"userAgent,omitempty"`
}

type n1qlConfigurationChangeEvent struct {
	Timestamp  string         `json:"timestamp"`
	RealUserid adt.RealUserId `json:"real_userid"`
	Uuid       string         `json:"uuid"`
}
