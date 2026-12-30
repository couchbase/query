//  Copyright 2017-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package gsi

import (
	"encoding/json"
	go_er "errors"
	"fmt"
	"io/ioutil"
	"maps"
	go_http "net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/couchbase/query/accounting"
	acct_resolver "github.com/couchbase/query/accounting/resolver"
	"github.com/couchbase/query/aus"
	"github.com/couchbase/query/auth"
	config_resolver "github.com/couchbase/query/clustering/resolver"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/datastore/resolver"
	"github.com/couchbase/query/datastore/system"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/execution"
	"github.com/couchbase/query/functions"
	"github.com/couchbase/query/functions/constructor"
	"github.com/couchbase/query/functions/storage"
	"github.com/couchbase/query/logging"
	log_resolver "github.com/couchbase/query/logging/resolver"
	"github.com/couchbase/query/natural/knowledge"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/prepareds"
	"github.com/couchbase/query/server"
	"github.com/couchbase/query/server/http"
	"github.com/couchbase/query/server/http/router"
	"github.com/couchbase/query/settings"
	"github.com/couchbase/query/timestamp"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
	diffpkg "github.com/kylelemons/godebug/diff"
)

/*
Global variables accessed by individual test cases for
Couchbase server. Site_CBS, Auth_param, Pool_CBS
and Namespace_CBS represent the site, server authentication
parameters the ip of the couchbase server instance
and the namespace.
*/
var Site_CBS = "http://"
var Username = "Administrator"
var Password = "password"
var Auth_param = "Administrator:password"
var Pool_CBS = "127.0.0.1:8091/"
var FTS_CBS = "127.0.0.1:8094/"
var Query_CBS = "127.0.0.1:6093" // so we can start a test instance with a listener
var FTS_API_PATH = "api/index/"
var Namespace_CBS = "default"
var Consistency_parameter = datastore.SCAN_PLUS
var curlAllowlist = map[string]interface{}{"all_access": true}
var NodeServices = "pools/default/nodeServices"
var Subpath_advise = []string{"indexes", "covering_indexes"}

func init() {

	Pool_CBS = server.GetIP(true) + ":8091/"

	logger, _ := log_resolver.NewLogger("golog")
	logging.SetLogger(logger)
	logging.RedirectStdlibLog()
}

type RunResult struct {
	Results            []interface{}
	Warnings           []errors.Error
	Err                errors.Error
	SortCount          int
	GeneratedStatement bool
	// GeneratedStatementExecuted mirrors server.BaseRequest.NaturalStatementExecuted():
	// true when a generated statement was actually executed, false when it was
	// generated but not (e.g. show-only or a non-executable statement kind).
	// Only meaningful when GeneratedStatement is true.
	GeneratedStatementExecuted bool
	// ChatId is the natural-language conversation id associated with the
	// request. For a BEGIN CHAT request it carries the server-minted id back to
	// the caller; empty otherwise.
	ChatId string
	// RequestTokens is this request's own LLM token usage
	// (promptTokens/completionTokens/totalTokens), mirroring the "requestTokens"
	// response field. Nil when none was spent (non-natural request, Capella path,
	// or a lifecycle command that made no LLM call), matching FmtNaturalRequestTokens.
	RequestTokens map[string]interface{}
	// ChatTokens is the running conversation total, mirroring the "chatTokens"
	// response field. Nil for a non-chat request or a Capella-path chat, matching
	// FmtNaturalChatTokens.
	ChatTokens map[string]interface{}
}

type MockQuery struct {
	server.BaseRequest
	response    *MockResponse
	resultCount int
}

type MockServer struct {
	sync.RWMutex
	prepDone   map[string]bool
	txgroups   []string
	server     *server.Server
	acctstore  accounting.AccountingStore
	httpServer go_http.Server
}

func (this *MockServer) ShutdownHttpServer() {
	this.httpServer.Close()
}

// Number of requests that can run at the same time: only one unless set
func (this *MockServer) SetServicers(servicers int) {
	this.server.SetServicers(servicers)
}

// node level auto-prepare (requests do not set it)
func (this *MockServer) SetAutoPrepare(autoPrepare bool) {
	this.server.SetAutoPrepare(autoPrepare)
}

func SetConsistencyParam(consistency_parameter datastore.ScanConsistency) {
	Consistency_parameter = consistency_parameter
}

func (this *MockQuery) Output() execution.Output {
	return this
}

func (this *MockQuery) Fail(err errors.Error) {
	defer this.Stop(server.FATAL)
	this.response.err = err
	close(this.response.done)
}

func (this *MockQuery) Error(err errors.Error) {
	if this.response.err == nil {
		this.response.err = err
	}
}

func (this *MockQuery) SetErrors(errs errors.Errors) {
	for _, err := range errs {
		this.Error(err)
	}
}

func (this *MockQuery) Execute(srvr *server.Server, context *execution.Context, reqType string, signature value.Value,
	startTx bool) {

	select {
	case <-this.Results():
		this.Stop(server.COMPLETED)
	case <-this.StopExecute():
		this.Stop(server.STOPPED)

		// wait for operator before continuing
		<-this.Results()
	}

	if err, _ := context.DoStatementComplete(reqType, this.response.err == nil); err != nil {
		if this.response.err == nil {
			this.response.err = err
		}
	} else if context.TxContext() != nil && startTx {
		this.SetTransactionStartTime(context.TxContext().TxStartTime())
		this.SetTxTimeout(context.TxContext().TxTimeout())
	}
	close(this.response.done)
	this.response.sortCount = int(this.SortCount())
	if this.BaseRequest.Natural() != "" {
		this.response.generatedStmt = true

	}
}

func (this *MockQuery) Failed(srvr *server.Server) {
	this.Stop(server.FATAL)
}

func (this *MockQuery) CompletedNaturalRequest(srvr *server.Server) {
	this.response.generatedStmt = true
	this.Stop(server.COMPLETED)
	close(this.response.done)
}

func (this *MockQuery) IncrementStatementCount() {
	// NOTHING TO DO
}

func (this *MockQuery) Expire(state server.State, timeout time.Duration) {
	defer this.Stop(state)

	this.response.err = errors.NewError(nil, "Query timed out")
	close(this.response.done)
}

func (this *MockQuery) Halt(err errors.Error) {
	this.response.err = err
	close(this.response.done)
	this.Stop(server.FATAL)
}

func (this *MockQuery) SetUp() {
}

func (this *MockQuery) Alive() bool {
	return true
}

func (this *MockQuery) Result(item value.AnnotatedValue) bool {
	bytes, err := json.Marshal(item)
	if err != nil {
		panic(err.Error())
	}

	this.resultCount++

	var resultLine interface{}

	json.Unmarshal(bytes, &resultLine)

	this.response.results = append(this.response.results, resultLine)
	return true
}

func (this *MockQuery) Loga(l logging.Level, f func() string) {
}

func (this *MockQuery) LogLevel() logging.Level {
	return logging.NONE
}

func (this *MockQuery) SetAdmissionWaitTime(d time.Duration) {
}

func (this *MockQuery) AdmissionWaitTime() time.Duration {
	return 0
}

type MockResponse struct {
	err           errors.Error
	results       []interface{}
	generatedStmt bool
	warnings      []errors.Error
	done          chan bool
	sortCount     int
}

func (this *MockResponse) NoMoreResults() {
	close(this.done)
}

/*
Scan consistency implementation. The default
is set to REQUEST_PLUS.
*/
type scanConfigImpl struct {
	scan_level datastore.ScanConsistency
}

func (this *scanConfigImpl) ScanConsistency() datastore.ScanConsistency {
	return this.scan_level
}

func (this *scanConfigImpl) ScanWait() time.Duration {
	return 0
}

func (this *scanConfigImpl) ScanVectorSource() timestamp.ScanVectorSource {
	return &http.ZeroScanVectorSource{}
}

func (this *scanConfigImpl) SetScanConsistency(consistency datastore.ScanConsistency) interface{} {
	return this
}

func (this *MockServer) doStats(request *MockQuery) {
	request.CompleteRequest(0, 0, 0, request.resultCount, 0, 0, nil, this.server, 0, false)
}

func (this *MockServer) getTxId(group int) string {
	this.RLock()
	defer this.RUnlock()
	if group < len(this.txgroups) {
		return this.txgroups[group]
	}
	return ""
}

func (this *MockServer) setTxId(group int, txId string) {
	this.Lock()
	defer this.Unlock()
	if group < len(this.txgroups) {
		this.txgroups[group] = txId
	}
}

func (this *MockServer) saveTxId(group int, reqType string, res []interface{}) {
	var txId string
	switch reqType {
	case "START_TRANSACTION":
		if len(res) > 0 {
			if fields, ok := res[0].(map[string]interface{}); ok {
				txId, _ = fields["txid"].(string)
			}
		}
		this.setTxId(group, txId)
	case "ROLLBACK", "COMMIT":
		this.setTxId(group, txId)
	}
}

var _ALL_USERS = auth.NewCredentials(
	"customerowner", "customerpass",
	"ordersowner", "orderspass",
	"productowner", "productpass",
	"purchaseowner", "purchasepass",
	"reviewowner", "reviewpass",
	"shellTestowner", "shellTestpass",
)

var _TEST_ADMIN_USER = map[string]string{
	"testAdmin": "testAdminpass",
}

// TestAdminUser returns the full admin credentials as a new map, so a caller
// cannot change the credentials other tests use.
func TestAdminUser() map[string]string {
	return maps.Clone(_TEST_ADMIN_USER)
}

/*
This method is used to execute the N1QL query represented by
the input argument (q) string using the NewBaseRequest method
as defined in the server request.go.
*/
func Run(mockServer *MockServer, queryParams map[string]interface{}, q, namespace string, namedArgs map[string]value.Value,
	positionalArgs value.Values, userArgs map[string]string) *RunResult {
	return run(mockServer, queryParams, q, namespace, namedArgs, positionalArgs, userArgs, false)
}

func RunPrepared(mockServer *MockServer, queryParams map[string]interface{}, q, namespace string, namedArgs map[string]value.Value,
	positionalArgs value.Values, userArgs map[string]string) *RunResult {
	return run(mockServer, queryParams, q, namespace, namedArgs, positionalArgs, userArgs, true)
}

/*
max_parallelism of a request: "max_parallelism" in the queryParams of the test case, else the environment variable
GSI_MAX_PARALLELISM for all of the tests, e.g. GSI_MAX_PARALLELISM=8 ./runtest.sh order_functions
Zero if there is neither: use the default. Negative for the number of CPUs.
*/
func getMaxParallelism(queryParams map[string]interface{}) int {
	if p, ok := queryParams["max_parallelism"]; ok {
		if n, ok := p.(float64); ok {
			return int(n)
		}
	}
	if n, err := strconv.Atoi(os.Getenv("GSI_MAX_PARALLELISM")); err == nil {
		return n
	}
	return 0
}

func run(mockServer *MockServer, queryParams map[string]interface{}, q, namespace string, namedArgs map[string]value.Value,
	positionalArgs value.Values, userArgs map[string]string, prepare bool) *RunResult {

	var metrics value.Tristate
	scan_consistency := Consistency_parameter

	if sc, ok := queryParams["scan_consistency"]; ok {
		if scv, ok := sc.(string); ok {
			switch scv {
			case "unbounded":
				scan_consistency = datastore.UNBOUNDED
			case "scan_plus":
				scan_consistency = datastore.SCAN_PLUS
			case "at_plus":
				scan_consistency = datastore.AT_PLUS
			}
		}
	}

	consistency := &scanConfigImpl{scan_level: scan_consistency}

	mr := &MockResponse{
		results: []interface{}{}, warnings: []errors.Error{}, done: make(chan bool),
	}
	query := &MockQuery{
		response: mr,
	}

	server.NewBaseRequest(&query.BaseRequest)

	if prepare {
		prepared, err := PrepareStmt(mockServer, queryParams, namespace, q, userArgs)
		if err != nil {
			return &RunResult{nil, nil, err, -1, false, false, "", nil, nil}
		}
		query.SetPrepared(prepared)
		query.SetType(prepared.Type())
	} else {
		query.SetStatement(q)
	}
	query.SetNamedArgs(namedArgs)
	query.SetPositionalArgs(positionalArgs)
	query.SetNamespace(namespace)
	query.SetReadonly(value.FALSE)
	query.SetMetrics(metrics)
	query.SetSignature(value.TRUE)
	query.SetPretty(value.TRUE)
	query.SetScanConfiguration(consistency)
	query.SetUseCBO(false)
	mockServer.server.SetAllowlist(curlAllowlist)
	query.SetMemoryQuota(util.GiB * 256) // on but no practical limit; to catch "underflow" problems

	var gv int
	if txGroup, txOk := queryParams["txgroup"]; txOk {
		gvf, _ := txGroup.(float64)
		gv = int(gvf)
	}
	query.SetTxId(mockServer.getTxId(gv))

	if s, ok := queryParams["durability_level"]; ok {
		if dl, ok := s.(string); ok && dl != "" {
			query.SetDurabilityLevel(datastore.DurabilityNameToLevel(dl))
		}
	}

	if s, ok := queryParams["txtimeout"]; ok {
		if st, ok := s.(string); ok {
			if d, err := time.ParseDuration(st); err == nil {
				query.SetTxTimeout(d)
			}
		}
	}

	if s, ok := queryParams["kvtimeout"]; ok {
		if sk, ok := s.(string); ok && sk != "" {
			if kvTimeout, e := time.ParseDuration(sk); e != nil {
				query.SetKvTimeout(kvTimeout)
			}
		}
	}

	if s, ok := queryParams["preserve_expiry"]; ok {
		if b, ok := s.(bool); ok && b {
			query.SetPreserveExpiry(b)
		}
	}

	if txImplict, ok := queryParams["tximplicit"]; ok {
		if b, ok := txImplict.(bool); ok && b {
			query.SetTxImplicit(b)
		}
	}

	if s, ok := queryParams["query_context"]; ok {
		if qcs, ok := s.(string); ok && qcs != "" {
			query.SetQueryContext(qcs)
		}
	}

	if s, ok := queryParams["use_cbo"]; ok {
		if b, ok := s.(bool); ok && b {
			query.SetUseCBO(b)
		}
	}

	if n := getMaxParallelism(queryParams); n != 0 {
		// a request can't exceed the value of the server, which is the one of the cluster settings
		mockServer.server.SetMaxParallelism(n)
		query.SetMaxParallelism(n)
	}

	if f, ok := queryParams["n1ql_feat_ctrl"]; ok {
		if fc, ok := f.(float64); ok {
			query.SetFeatureControls(uint64(fc))
		}
	}

	if nlcred, ok := queryParams["natural_cred"]; ok {
		if nlcred, ok := nlcred.(string); ok {
			query.SetNaturalCred(nlcred)
		}
	}

	if nlorgid, ok := queryParams["natural_orgid"]; ok {
		if nlorgid, ok := nlorgid.(string); ok {
			query.SetNaturalOrganizationId(nlorgid)
		}
	}

	if nlhint, ok := queryParams["natural_hint"]; ok {
		if nlhint, ok := nlhint.(string); ok {
			query.SetNaturalHint(nlhint)
		}
	}

	// natural_chatid identifies an existing conversation. When set, a natural
	// language request follows the conversational path instead of a one-shot
	// generation, mirroring the REST "natural_chatid" request parameter.
	if nlchat, ok := queryParams["natural_chatid"]; ok {
		if nlchat, ok := nlchat.(string); ok {
			query.SetNaturalChatId(nlchat)
		}
	}

	// natural_config carries the LLM provider/model/credentials/endpoint for a
	// natural language request. It is a JSON object, mirroring the REST
	// "natural_config" request parameter, and is validated by the natural
	// package once the request is processed.
	if nlcfg, ok := queryParams["natural_config"]; ok && nlcfg != nil {
		query.SetNaturalConfig(value.NewValue(nlcfg))
	}

	err := query.ProcessNatural()
	if err != nil {
		return &RunResult{nil, nil, err, -1, false, false, "", nil, nil}
	}

	if userArgs == nil {
		query.SetCredentials(_ALL_USERS)
	} else {
		users := auth.NewCredentials()
		for k, v := range userArgs {
			users.Set(k, v)
		}
		query.SetCredentials(users)
	}
	//	query.BaseRequest.SetIndexApiVersion(datastore.INDEX_API_3)
	//	query.BaseRequest.SetFeatureControls(util.N1QL_GROUPAGG_PUSHDOWN)
	defer mockServer.doStats(query)

	var ret bool
	if query.TxId() != "" {
		ret = mockServer.server.PlusServiceRequest(query)
	} else {
		ret = mockServer.server.ServiceRequest(query)
	}

	if !ret {
		mockServer.saveTxId(gv, query.Type(), nil)
		return &RunResult{nil, nil, errors.NewError(nil, "Query timed out"), -1, false, false, "", nil, nil}
	}

	// wait till all the results are ready
	<-mr.done
	mockServer.saveTxId(gv, query.Type(), mr.results)
	// Execution-time Fatal() errors go through the promoted BaseRequest.Fatal() which
	// stores them in BaseRequest.errors, bypassing MockQuery.Error()/MockQuery.Fail()
	// that set MockResponse.err. Surface them here so tests can match on them.
	if mr.err == nil {
		if errs := query.Errors(); len(errs) > 0 {
			mr.err = errs[0]
		}
	}
	return &RunResult{mr.results, query.Warnings(), mr.err, mr.sortCount, mr.generatedStmt, query.NaturalStatementExecuted(),
		query.NaturalChatId(), query.FmtNaturalRequestTokens(), query.FmtNaturalChatTokens()}
}

/*
Used to specify the N1QL nodes options using the method NewServer
as defined in server/server.go.

startHttpServer: Whether an HTTP Server must be created and started
*/
func Start(site, pool, namespace string, setGlobals, startHttpServer bool) *MockServer {

	nullSecurityConfig := &datastore.ConnectionSecurityConfig{}

	mockServer := &MockServer{}
	mockServer.prepDone = make(map[string]bool)
	mockServer.txgroups = make([]string, 16)
	ds, err := resolver.NewDatastore(site + pool)
	if err != nil {
		logging.Errorf("%v", err.Error())
		os.Exit(1)
	}
	ds.SetConnectionSecurityConfig(nullSecurityConfig)

	acctstore, err := acct_resolver.NewAcctstore("stub:")
	if err != nil {
		logging.Errorf("Could not connect to acctstore: %v", err)
	}

	sys, err := system.NewDatastore(ds, acctstore, true)
	if err != nil {
		logging.Errorf("%v", err.Error())
		os.Exit(1)
	}
	ds.SetConnectionSecurityConfig(nullSecurityConfig)

	if setGlobals {
		datastore.SetDatastore(ds)
		datastore.SetSystemstore(sys)
	}

	configstore, err := config_resolver.NewConfigstore("stub:", "")
	if err != nil {
		logging.Errorf("Could not connect to configstore: %v", err)
	}

	// Start the prepared statement cache
	prepareds.PreparedsInit(1024)

	// Start the UDF cache
	functions.FunctionsInit(1024, storage.UseSystemStorage)

	// Start the completed requests log - keep it small and busy
	server.RequestsInit(0, 8, 10)

	// Start the dictionary cache
	server.InitDictionaryCache(1024)

	srv, err := server.NewServer(ds, sys, configstore, acctstore, namespace,
		false, 10, 10, 1, 1, 16, 0, false, false, true, true,
		server.ProfOff, false, nil)
	if err != nil {
		logging.Errorf("%v", err.Error())
		os.Exit(1)
	}

	server.SetActives(http.NewActiveRequests(srv))
	srv.SetAllowlist(curlAllowlist)

	prepareds.PreparedsReprepareInit(ds, sys)

	jsevalPath := ""
	if path := os.Getenv("JSEVALUATOR_PATH"); path != "" {
		jsevalPath = path
	}

	// create an HTTP server
	if startHttpServer {
		router := router.NewRouter()
		httpSrv := &go_http.Server{
			Handler:           router,
			Addr:              Query_CBS,
			ReadHeaderTimeout: 5 * time.Second,
		}

		constructor.Init(router, 6, jsevalPath)
		go httpSrv.ListenAndServe()

	} else {
		constructor.Init(nil, 6, jsevalPath)
	}
	knowledge.Init()

	srv.SetKeepAlive(1 << 10)

	settings.InitSettings()

	storage.Migrate()
	server.MigrateDictionary()

	// Initialize configurations for AUS
	aus.InitAus(srv)

	mockServer.server = srv
	mockServer.acctstore = acctstore

	return mockServer
}

func dropResultEntry(result interface{}, e string) {
	switch v := result.(type) {
	case map[string]interface{}:
		delete(v, e)
		for _, f := range v {
			dropResultEntry(f, e)
		}
	case []interface{}:
		for _, f := range v {
			dropResultEntry(f, e)
		}
	}
}

func dropResultsEntry(results []interface{}, entry interface{}) {
	e := fmt.Sprintf("%v", entry)
	for _, r := range results {
		dropResultEntry(r, e)
	}
}

func addResultsEntry(newResults, results []interface{}, entry interface{}) {
	e := fmt.Sprintf("%v", entry)
	for i, r := range results {
		v, ok := r.(map[string]interface{})
		if ok {
			newV, ok := newResults[i].(map[string]interface{})
			if ok {
				newV[e] = v[e]
			}
		}
	}
}

func FtestCaseFile(fname string, prepared, explain bool, qc *MockServer, namespace string) (fin_stmt string, errstring error) {
	fin_stmt = ""

	ffname, e := filepath.Abs(fname)
	if e != nil {
		ffname = fname
	}

	/* Reads the input file and returns its contents in the form
	   of a byte array.
	*/
	b, err := ioutil.ReadFile(fname)
	if err != nil {
		errstring = go_er.New(fmt.Sprintf("ReadFile failed: %v", err))
		return
	}

	var cases []map[string]interface{}

	err = json.Unmarshal(b, &cases)
	if err != nil {
		errstring = go_er.New(fmt.Sprintf("couldn't json unmarshal: %v, err: %v", string(b), err))
		return
	}
	for i, c := range cases {
		d, ok := c["disabled"]
		if ok {
			disabled := d.(bool)
			if disabled == true {
				continue
			}
		}

		/* Handles all queries to be run against CBServer and Datastore */
		v, ok := c["statements"]
		if !ok || v == nil {
			errstring = go_er.New(fmt.Sprintf("missing statements for case file: %v, index: %v%s", ffname, i, findIndex(b, i)))
			return
		}
		statements := strings.TrimSpace(v.(string))
		// when statement starts with PREPARE or EXECUTE
		// just run the statement as is
		slen := len(statements)
		if slen > 8 {
			slen = 8
		}
		prefix := strings.ToLower(statements[0:slen])
		if strings.HasPrefix(prefix, "prepare") || strings.HasPrefix(prefix, "execute") {
			prepared = false
		}

		var ordered bool
		if o, ook := c["ordered"]; ook {
			ordered = o.(bool)
		}

		fin_stmt = strconv.Itoa(i) + ": " + statements
		var namedArgs map[string]value.Value
		var positionalArgs value.Values
		var userArgs map[string]string
		var queryParams map[string]interface{}
		if n, ok1 := c["namedArgs"]; ok1 {
			nv := value.NewValue(n)
			size := len(nv.Fields())
			if size == 0 {
				size = 1
			}
			namedArgs = make(map[string]value.Value, size)
			for f, v := range nv.Fields() {
				namedArgs[f] = value.NewValue(v)
			}
		}
		if p, ok2 := c["positionalArgs"]; ok2 {
			if pa, ok3 := p.([]interface{}); ok3 {
				for _, v := range pa {
					positionalArgs = append(positionalArgs, value.NewValue(v))
				}
			}
		}
		if qp, ok := c["queryParams"]; ok {
			queryParams, _ = qp.(map[string]interface{})
		}
		if u, ok_u := c["userArgs"]; ok_u {
			uv, ok_uv := value.NewValue(u).Actual().(map[string]interface{})
			if ok_uv {
				userArgs = make(map[string]string, len(uv))
				for user, password := range uv {
					userArgs[user] = password.(string)
				}
			}
		}

		// natural_cred/natural_orgid select the legacy Capella (iQ) path
		// (IsCapellaPath is true when either is set). Do NOT inject them into a
		// case that carries its own natural_config: such a case is exercising the
		// direct ai_gateway path and must keep using natural_config, not be forced
		// onto the Capella path just because creds happen to be exported.
		_, hasNaturalConfig := queryParams["natural_config"]
		if naturalCred := os.Getenv("natural_cred"); naturalCred != "" && !hasNaturalConfig {
			if queryParams == nil {
				queryParams = map[string]interface{}{}
			}
			queryParams["natural_cred"] = naturalCred
		}
		if naturalOrgID := os.Getenv("natural_orgid"); naturalOrgID != "" && !hasNaturalConfig {
			if queryParams == nil {
				queryParams = map[string]interface{}{}
			}
			queryParams["natural_orgid"] = naturalOrgID
		}
		if naturalHint := os.Getenv("natural_hint"); naturalHint != "" {
			if queryParams == nil {
				queryParams = map[string]interface{}{}
			}
			queryParams["natural_hint"] = naturalHint
		}

		if explain {
			errstring = checkExplain(qc, queryParams, namespace, statements, c, ordered, namedArgs, positionalArgs, userArgs, fname, i, b)
			if errstring != nil {
				return
			}
		}

		errCodeExpected := int(0)
		if v, ok = c["errorCode"]; ok {
			errCodeExpectedf, _ := v.(float64)
			errCodeExpected = int(errCodeExpectedf)
		}

		warnCodeExpected := int(0)
		if v, ok = c["warningCode"]; ok {
			warnCodeExpectedf, _ := v.(float64)
			warnCodeExpected = int(warnCodeExpectedf)
		}

		// no index, test infrastructure can't handle this.
		var rr *RunResult
		if prepared && errCodeExpected != 4000 {
			rr = RunPrepared(qc, queryParams, statements, namespace, namedArgs, positionalArgs, userArgs)
		} else {
			rr = Run(qc, queryParams, statements, namespace, namedArgs, positionalArgs, userArgs)
		}

		errExpected := ""
		v, ok = c["error"]
		if ok {
			errExpected = v.(string)
		}

		warnExpected := ""
		v, ok = c["warning"]
		if ok {
			warnExpected = v.(string)
		}

		if rr.Err != nil {
			if errCodeExpected == int(rr.Err.Code()) {
				continue
			}
			marshalledErr, _ := json.Marshal(rr.Err)
			errStr := string(marshalledErr)

			if errExpected == "" {
				errstring = go_er.New(fmt.Sprintf("unexpected err: %v\nstatements: %v\n"+
					"      file: %v\n     index: %v%s\n\n", errStr, statements, ffname, i, findIndex(b, i)))
				return
			}

			if !rr.Err.ContainsText(errExpected) {
				errstring = go_er.New(fmt.Sprintf("Mismatched error:\nexpected: %s\n  actual: %s\n"+
					"      file: %v\n     index: %v%s\n\n", errExpected, errStr, ffname, i, findIndex(b, i)))
				return
			}

			continue
		}
		if errExpected != "" {
			errstring = go_er.New(fmt.Sprintf("did not see the expected err: %v\nstatements: %v\n"+
				"      file: %v\n     index: %v%s\n\n", errExpected, statements, ffname, i, findIndex(b, i)))
			return
		}
		if errCodeExpected != 0 {
			errstring = go_er.New(fmt.Sprintf("did not see the expected err: %v\nstatements: %v\n"+
				"      file: %v\n     index: %v%s\n\n", errCodeExpected, statements, ffname, i, findIndex(b, i)))
			return
		}

		if len(rr.Warnings) > 0 {
			if warnExpected == "" && warnCodeExpected == 0 {
				errstring = go_er.New(fmt.Sprintf("unexpected warning(s):\n%s\nstatements: %v\n"+
					"      file: %v\n     index: %v%s\n\n", prettyPrint(rr.Warnings), statements, ffname, i, findIndex(b, i)))
				return
			}

			found := false
			for _, w := range rr.Warnings {
				if int(w.Code()) == warnCodeExpected || (len(warnExpected) > 0 && w.ContainsText(warnExpected)) {
					found = true
				}
			}

			if !found {
				if warnExpected != "" {
					errstring = go_er.New(fmt.Sprintf("Missing expected warning: %s\nstatements: %v\n"+
						"      file: %v\n     index: %v%s\n\n", warnExpected, statements, ffname, i, findIndex(b, i)))
				} else {
					errstring = go_er.New(fmt.Sprintf("Missing expected warning: %v\nstatements: %v\n"+
						"      file: %v\n     index: %v%s\n\n", warnCodeExpected, statements, ffname, i, findIndex(b, i)))
				}
				return
			}

			continue
		}
		if warnExpected != "" {
			errstring = go_er.New(fmt.Sprintf("did not see the expected warning: %v\nstatements: %v\n"+
				"      file: %v\n     index: %v%s\n\n", warnExpected, statements, ffname, i, findIndex(b, i)))
			return
		}
		if warnCodeExpected != 0 {
			errstring = go_er.New(fmt.Sprintf("did not see the expected warning: %v\nstatements: %v\n"+
				"      file: %v\n     index: %v%s\n\n", warnCodeExpected, statements, ffname, i, findIndex(b, i)))
			return
		}

		// ignore certain parts of the results if we need to
		// we handle scalars and array of scalars, ignore the rest
		// filter only applied to first level fields
		ignore, ok := c["ignore"]
		if ok {
			switch ignore.(type) {
			case []interface{}:
				for _, v := range ignore.([]interface{}) {
					switch v.(type) {
					case []interface{}:
					case map[string]interface{}:
					default:
						dropResultsEntry(rr.Results, v)
					}
				}
			case map[string]interface{}:
			default:
				dropResultsEntry(rr.Results, ignore)
			}
		}

		// opposite of ignore - only select certain fields
		// again, we handle scalars and the scalars in an array
		accept, ok := c["accept"]
		if ok {
			newResults := make([]interface{}, len(rr.Results))
			switch accept.(type) {
			case []interface{}:
				for j, _ := range rr.Results {
					newResults[j] = make(map[string]interface{}, len(accept.([]interface{})))
				}
				for _, v := range accept.([]interface{}) {
					switch v.(type) {
					case []interface{}:
					case map[string]interface{}:
					default:
						addResultsEntry(newResults, rr.Results, v)
					}
				}
			case map[string]interface{}:
			default:
				for j, _ := range rr.Results {
					newResults[j] = make(map[string]interface{}, 1)
				}
				addResultsEntry(newResults, rr.Results, accept)
			}
			rr.Results = newResults
		}
		v, ok = c["results"]
		if ok {
			if isAdvise, ok := c["advise"]; ok {
				if isAdvise, ok := isAdvise.(bool); ok && isAdvise {
					resultsExpected := v.([]interface{})
					for _, sub := range Subpath_advise {
						okres := doResultsMatch(getAdviseResults(sub, rr.Results), getAdviseResults(sub, resultsExpected), ordered,
							statements, fname, i, b)
						if okres != nil {
							errstring = okres
							return
						}
					}
				}
			} else {
				resultsExpected := v.([]interface{})
				okres := doResultsMatch(rr.Results, resultsExpected, ordered, statements, fname, i, b)
				if okres != nil {
					errstring = okres
					return
				}
			}
		}
		v, ok = c["rr.SortCount"]
		if ok {
			expectedSortCount := int(v.(float64))
			if rr.SortCount != expectedSortCount {
				errstring = go_er.New(fmt.Sprintf("rr.SortCount %v doesn't match expected %v\nstatement: %v\n"+
					"     file: %v\n    index: %v%s\n\n", rr.SortCount, expectedSortCount, statements, ffname, i, findIndex(b, i)))
				return
			}
		}

		v, ok = c["generated_statment"]
		if ok {
			expectedStatment := v.(bool)
			if rr.GeneratedStatement != expectedStatment {
				errstring = go_er.New(fmt.Sprintf("rr.GeneratedStatement %v doesn't match expected %v\nstatement: %v\n"+
					"     file: %v\n    index: %v%s\n\n", rr.GeneratedStatement, expectedStatment, statements, ffname, i, findIndex(b, i)))
			}
		}
	}
	return fin_stmt, nil
}

/*
Matches expected results with the results obtained by
running the queries.
*/
func doResultsMatch(resultsActual, resultsExpected []interface{}, ordered bool, stmt, fname string, i int,
	content []byte) (errstring error) {

	ffname, e := filepath.Abs(fname)
	if e != nil {
		ffname = fname
	}
	if len(resultsActual) != len(resultsExpected) {
		return go_er.New(fmt.Sprintf("results length doesn't match; expected %v have %v\n%v\n"+
			"statement: %v\n     file: %v\n    index: %v%s\n\n",
			len(resultsExpected), len(resultsActual),
			diff(resultsExpected, resultsActual), stmt, ffname, i, findIndex(content, i)))
	}

	if ordered {
		if !reflect.DeepEqual(resultsActual, resultsExpected) {
			return go_er.New(fmt.Sprintf("results don't match\n%v\n"+
				"statement: %v\n     file: %v\n    index: %v%s\n\n",
				diff(resultsExpected, resultsActual), stmt, ffname, i, findIndex(content, i)))
		}
	} else {
	nextresult:
		for _, re := range resultsExpected {
			for j, ra := range resultsActual {
				if ra != nil && reflect.DeepEqual(ra, re) {
					if j < len(resultsActual)-1 {
						copy(resultsActual[j:], resultsActual[j+1:])
					}
					resultsActual = resultsActual[:len(resultsActual)-1]
					continue nextresult
				}
			}
			return go_er.New(fmt.Sprintf("results don't match\n%v\nis not present in remaining results:\n%v\n"+
				"statement: %v\n     file: %v\n    index: %v%s\n\n",
				prettyPrint(re), prettyPrint(resultsActual), stmt, ffname, i, findIndex(content, i)))
		}

	}

	return nil
}

func diff(a interface{}, b interface{}) string {
	return diffpkg.Diff(prettyPrint(a), prettyPrint(b))
}

func prettyPrint(what interface{}) string {
	res, err := json.MarshalIndent(what, "", "  ")
	if err != nil {
		res = []byte(fmt.Sprintf("%v", what))
	}
	return string(res)
}

// Search the file content trying to locate the line the index in question starts on
func findIndex(content []byte, index int) string {
	if content == nil {
		return ""
	}
	curIdx := 0
	elementLevel := 0
	line := 1
	quote := byte(0)
	skipNext := false
	for _, b := range content {
		if skipNext {
			skipNext = false
			continue
		}
		if quote != byte(0) {
			if b == byte('\\') {
				skipNext = true
			} else if b == quote {
				quote = byte(0)
			} else if b == byte('\n') {
				line++
			}
		} else if b == byte('"') {
			quote = b
		} else if b == byte('\n') {
			line++
		} else if b == byte('{') {
			if elementLevel == 0 {
				if curIdx == index {
					return fmt.Sprintf(" (line: %d)", line)
				}
				curIdx++
			}
			elementLevel++
		} else if b == byte('}') {
			elementLevel--
		}
	}
	return ""
}

func checkExplain(qc *MockServer, queryParams map[string]interface{}, namespace string, statement string, c map[string]interface{},
	ordered bool, namedArgs map[string]value.Value, positionalArgs value.Values, userArgs map[string]string, fname string, i int,
	content []byte) (errstring error) {

	var ev map[string]interface{}

	e, ok := c["explain"]
	if ok {
		ev, ok = e.(map[string]interface{})
	}

	if !ok {
		return
	}

	var eStmt string
	var erExpected []interface{}

	ed, dok := ev["disabled"]
	es, sok := ev["statement"]
	er, rok := ev["results"]
	ea, aok := ev["use_args"]

	if dok {
		if disabled := ed.(bool); disabled {
			return
		}
	}

	if sok {
		eStmt, sok = es.(string)
	}

	if !sok {
		return
	}

	if rok {
		erExpected, rok = er.([]interface{})
	}

	useArgs := false
	if aok {
		var bv bool
		if bv, aok = ea.(bool); aok {
			useArgs = bv
		}
	}
	if !useArgs {
		namedArgs = nil
		positionalArgs = nil
	}

	explainStmt := "EXPLAIN " + statement
	rr := Run(qc, queryParams, explainStmt, namespace, namedArgs, positionalArgs, userArgs)
	if rr.Err != nil {
		return go_er.New(fmt.Sprintf("(%v) error actual: code - %d, msg - %s\n"+
			"      file: %v\n     index: %v%s", explainStmt, rr.Err.Code(), rr.Err.Error(), fname, i, findIndex(content, i)))
	} else if len(rr.Results) != 1 {
		return go_er.New(fmt.Sprintf("(%v) unexpected number of results returned (%d)\n"+
			"      file: %v\n     index: %v%s", explainStmt, len(rr.Results), fname, i, findIndex(content, i)))
	}

	namedParams := make(map[string]value.Value, 1)
	namedParams["explan"] = value.NewValue(rr.Results[0])

	rr = Run(qc, queryParams, eStmt, namespace, namedParams, nil, nil)
	if rr.Err != nil {
		return go_er.New(fmt.Sprintf("unexpected err: code - %d, msg - %s\nstatement: %v\n"+
			"     file: %v\n    index: %v%s", rr.Err.Code(), rr.Err.Error(), eStmt, fname, i, findIndex(content, i)))
	}

	if rok {
		return doResultsMatch(rr.Results, erExpected, ordered, eStmt, fname, i, content)
	}

	return
}

func PrepareStmt(qc *MockServer, queryParams map[string]interface{}, namespace, statement string,
	userArgs map[string]string) (*plan.Prepared, errors.Error) {

	feat_ctrl := util.GetN1qlFeatureControl()
	if !util.IsFeatureEnabled(feat_ctrl, util.N1QL_ENCODED_PLAN) {
		util.SetN1qlFeatureControl(feat_ctrl & ^util.N1QL_ENCODED_PLAN)
		defer util.SetN1qlFeatureControl(feat_ctrl)
	}

	var queryContext string
	if s, ok := queryParams["query_context"]; ok {
		queryContext, _ = s.(string)
	}
	prepareStmt := "PREPARE " + statement
	rr := Run(qc, queryParams, prepareStmt, namespace, nil, nil, userArgs)
	if rr.Err != nil {
		return nil, rr.Err
	}
	if len(rr.Results) != 1 {
		return nil, errors.NewError(nil, fmt.Sprintf("Error %#v FOR (%v)", prepareStmt, rr.Results))
	}
	ra := rr.Results[0].(map[string]interface{})

	// if already tried decodeing just get on with it
	qc.RLock()
	done := qc.prepDone[statement]
	qc.RUnlock()
	if done {
		return prepareds.GetPreparedWithContext(ra["name"].(string), queryContext, make(map[string]bool, 1), 0, nil,
			settings.PS_MODE_DEFAULT, settings.PS_ERROR_DEFAULT, datastore.UNBOUNDED, logging.NULL_LOG)
	}

	// we redecode the encoded plan to make sure that we can transmit it correctly across nodes
	rv, err, _ := prepareds.DecodePreparedWithContext(ra["name"].(string), queryContext, ra["encoded_plan"].(string),
		false, nil, false, false, false, false, settings.PS_MODE_DEFAULT, settings.PS_ERROR_DEFAULT, logging.NULL_LOG)
	if err != nil {
		return rv, err
	}
	qc.Lock()
	qc.prepDone[statement] = true
	qc.Unlock()
	return prepareds.GetPreparedWithContext(ra["name"].(string), queryContext, make(map[string]bool, 1), 0, nil,
		settings.PS_MODE_DEFAULT, settings.PS_ERROR_DEFAULT, datastore.UNBOUNDED, logging.NULL_LOG)
}

/*
Method to pass in parameters for site, pool and
namespace to Start method for Couchbase Server.

Use Start_cs() if the test does not require an HTTP Server
*/

func Start_cs(setGlobals bool) *MockServer {
	ms := Start(Site_CBS, Auth_param+"@"+Pool_CBS, Namespace_CBS, setGlobals, false)

	return ms
}

/*
Method to pass in parameters for site, pool and
namespace to Start method for Couchbase Server.

Use Start_cs_http() if the test requires an HTTP server to be started
*/
func Start_cs_http(setGlobals bool) *MockServer {
	ms := Start(Site_CBS, Auth_param+"@"+Pool_CBS, Namespace_CBS, setGlobals, true)

	return ms
}

func RunMatch(filename string, prepared, explain bool, qc *MockServer, t *testing.T) {

	matches, err := filepath.Glob(filename)
	if err != nil {
		t.Errorf("glob failed: %v", err)
	}

	for _, m := range matches {
		t.Logf("TestCaseFile: %v\n", m)
		stmt, errcs := FtestCaseFile(m, prepared, explain, qc, Namespace_CBS)

		if errcs != nil {
			if e, ok := errcs.(errors.Error); ok {
				b, _ := json.Marshal(e)
				t.Errorf("Error: %s", string(b))
			} else {
				t.Errorf("Error: %s", errcs.Error())
			}
			return
		}

		if stmt != "" {
			t.Logf(" %v\n", stmt)
		}

		fmt.Print("\nQuery : ", m, "\n\n")
	}

}

func RunStmt(mockServer *MockServer, q string) *RunResult {
	return Run(mockServer, nil, q, Namespace_CBS, nil, nil, nil)
}

/*
Removes the transaction metadata documents from the default collection of the bucket, for the tests that count all the documents
in it. The indexer doesn't index these documents, so they can only be deleted by key. There can be more than one page of them:
1024 active transaction records and the client record.
*/
func DeleteTransactionDocs(mockServer *MockServer, bucket string) error {
	last := ""
	for i := 0; i < 100; i++ {
		// the server does not allow for skipping more than 1000 documents: always get the first page of those left
		keys, err := listTransactionDocs(bucket)
		if err != nil || len(keys) == 0 {
			return err
		}
		if keys[0] == last {
			time.Sleep(100 * time.Millisecond) // deleted documents may still be listed for a while
		}
		last = keys[0]
		b, err := json.Marshal(keys)
		if err != nil {
			return err
		}
		if rr := RunStmt(mockServer, "DELETE FROM `"+bucket+"` USE KEYS "+string(b)); rr.Err != nil {
			return rr.Err
		}
	}
	return fmt.Errorf("unable to delete all of the transaction documents of %s", bucket)
}

func listTransactionDocs(bucket string) ([]string, error) {
	// keys from "_txn:" up to, but not including, "_txn;"
	req, err := go_http.NewRequest("GET", fmt.Sprintf("%s%spools/default/buckets/%s/docs?limit=1000&include_docs=false"+
		"&startkey=%%22_txn%%3A%%22&endkey=%%22_txn%%3B%%22", Site_CBS, Pool_CBS, bucket), nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(Username, Password)
	client := go_http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != go_http.StatusOK {
		return nil, fmt.Errorf("listing the documents of %s: %s", bucket, resp.Status)
	}

	var docs struct {
		Rows []struct {
			Id string `json:"id"`
		} `json:"rows"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&docs); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(docs.Rows))
	for _, row := range docs.Rows {
		ids = append(ids, row.Id)
	}
	return ids, nil
}

// Run a statement with Full Admin credentials
func RunAdminStmt(mockServer *MockServer, q string) *RunResult {
	return Run(mockServer, nil, q, Namespace_CBS, nil, nil, _TEST_ADMIN_USER)
}

// Run a statement, failing the test if it returns an error
func MustRunStmt(t *testing.T, mockServer *MockServer, q string) *RunResult {
	return mustRunStmt(t, mockServer, q, RunStmt)
}

// Same as MustRunStmt, but with Full Admin credentials
func MustRunAdminStmt(t *testing.T, mockServer *MockServer, q string) *RunResult {
	return mustRunStmt(t, mockServer, q, RunAdminStmt)
}

// Run a statement, retrying up to retries times with interval between attempts while it
// returns an error (e.g. a newly created collection not yet visible); fails the test if
// it still returns an error after the last attempt
func RetryRunStmt(t *testing.T, mockServer *MockServer, q string, retries int, interval time.Duration) *RunResult {
	return retryRunStmt(t, mockServer, q, retries, interval, RunStmt)
}

// Same as RetryRunStmt, but with Full Admin credentials
func RetryRunAdminStmt(t *testing.T, mockServer *MockServer, q string, retries int, interval time.Duration) *RunResult {
	return retryRunStmt(t, mockServer, q, retries, interval, RunAdminStmt)
}

func mustRunStmt(t *testing.T, mockServer *MockServer, q string, run func(*MockServer, string) *RunResult) *RunResult {
	rr := run(mockServer, q)
	if rr.Err != nil {
		t.Fatalf("%s: %v", q, rr.Err)
	}
	return rr
}

func retryRunStmt(t *testing.T, mockServer *MockServer, q string, retries int, interval time.Duration,
	run func(*MockServer, string) *RunResult) *RunResult {

	var rr *RunResult
	for i := 0; i <= retries; i++ {
		if i > 0 {
			time.Sleep(interval)
		}
		rr = run(mockServer, q)
		if rr.Err == nil {
			return rr
		}
	}
	t.Fatalf("%s: %v (after %d retries)", q, rr.Err, retries)
	return rr
}

func getAdviseResults(subpath string, result []interface{}) []interface{} {
	for _, v := range result {
		v, ok := value.NewValue(v).Actual().(map[string]interface{})
		if !ok {
			continue
		}
		v1, ok := v["advice"]
		if !ok {
			continue
		}
		v1a, ok := value.NewValue(v1).Actual().(map[string]interface{})
		if !ok {
			continue
		}
		v2, ok := v1a["adviseinfo"]
		if !ok {
			continue
		}
		v2a, ok := value.NewValue(v2).Actual().(map[string]interface{})
		if !ok {
			continue
		}
		v3, ok := v2a["recommended_indexes"]
		if !ok {
			continue
		}
		v3a, ok := value.NewValue(v3).Actual().(map[string]interface{})
		if !ok {
			continue
		}
		v4, ok := v3a[subpath]
		if ok {
			return value.NewValue(v4).Actual().([]interface{})
		}
		//for k4, v4 := range v3a {
		//	if k4 == subpath {
		//		return value.NewValue(v4).Actual().([]interface{})
		//	}
		//}

		//for _, v3 := range v2a {
		//	v3, ok := value.NewValue(v3).Actual().(map[string]interface{})
		//	if !ok {
		//		continue
		//	}
		//	for k4, v4 := range v3 {
		//		if k4 == "recommended_indexes" {
		//			v4, ok := value.NewValue(v4).Actual().(map[string]interface{})
		//			if !ok {
		//				continue
		//			}
		//			for k5, v5 := range v4 {
		//				if k5 == subpath {
		//					return value.NewValue(v5).Actual().([]interface{})
		//				}
		//			}
		//		}
		//	}
		//}
	}
	return nil
}
