//  Copyright 2013-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package test

import (
	"encoding/json"
	go_er "errors"
	"fmt"
	"io/ioutil"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"time"

	"github.com/couchbase/query/accounting"
	acct_resolver "github.com/couchbase/query/accounting/resolver"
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
	"github.com/couchbase/query/prepareds"
	"github.com/couchbase/query/server"
	"github.com/couchbase/query/server/http"
	"github.com/couchbase/query/settings"
	"github.com/couchbase/query/timestamp"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
	diffpkg "github.com/kylelemons/godebug/diff"
)

var Namespace_FS = "dimestore"
var Consistency_parameter = datastore.SCAN_PLUS

func init() {
	logger, _ := log_resolver.NewLogger("golog")
	logging.SetLogger(logger)
	logging.RedirectStdlibLog()
	runtime.GOMAXPROCS(1)
}

type RunResult struct {
	Results   []interface{}
	Warnings  []errors.Error
	Err       errors.Error
	SortCount int
}

type MockQuery struct {
	server.BaseRequest
	response    *MockResponse
	resultCount int
}

type MockServer struct {
	server    *server.Server
	acctstore accounting.AccountingStore
	dstore    datastore.Datastore
}

func (this *MockQuery) Output() execution.Output {
	return this
}

func (this *MockQuery) Fail(err errors.Error) {
	defer this.Stop(server.FATAL)
	this.response.err = err
	close(this.response.done)
}

func (this *MockQuery) CompletedNaturalRequest(srvr *server.Server) {
	this.response.generatedStmt = this.Statement()
	close(this.response.done)
	this.Stop(server.COMPLETED)
}

func (this *MockQuery) IncrementStatementCount() {
	// NOTHING TO DO
}

func (this *MockQuery) Execute(srvr *server.Server, context *execution.Context, reqType string, signature value.Value, dummy bool) {
	select {
	case <-this.Results():
		this.Stop(server.COMPLETED)
	case <-this.StopExecute():
		this.Stop(server.STOPPED)

		// wait for operator before continuing
		<-this.Results()
	}
	close(this.response.done)
	this.response.sortCount = int(this.SortCount())
}

func (this *MockQuery) Failed(srvr *server.Server) {
	this.Stop(server.FATAL)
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
		this.SetState(server.FATAL)
		panic(err.Error())
	}

	this.resultCount++

	var resultLine map[string]interface{}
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
	generatedStmt string
	warnings      []errors.Error
	done          chan bool
	sortCount     int
}

func (this *MockResponse) NoMoreResults() {
	close(this.done)
}

type scanConfigImpl struct {
	scan_level datastore.ScanConsistency
}

func (this *scanConfigImpl) ScanConsistency() datastore.ScanConsistency {
	return this.scan_level
}

func (this *scanConfigImpl) ScanWait() time.Duration {
	return 0
}

func (this *scanConfigImpl) SetScanConsistency(consistency datastore.ScanConsistency) interface{} {
	return this
}

func (this *scanConfigImpl) ScanVectorSource() timestamp.ScanVectorSource {
	return &http.ZeroScanVectorSource{}
}

func (this *MockServer) doStats(request *MockQuery) {
	request.CompleteRequest(0, 0, 0, request.resultCount, 0, 0, nil, this.server, 0, false)
}

var _ALL_USERS = auth.NewCredentials("dummy", "dummy")

func Run(mockServer *MockServer, p bool, q string, namedArgs map[string]value.Value, positionalArgs []value.Value,
	namespace string) *RunResult {
	return run(mockServer, p, q, namedArgs, positionalArgs, namespace, Consistency_parameter)
}

func RunUnbounded(mockServer *MockServer, p bool, q string, namedArgs map[string]value.Value, positionalArgs []value.Value,
	namespace string) *RunResult {
	return run(mockServer, p, q, namedArgs, positionalArgs, namespace, datastore.UNBOUNDED)
}

func run(mockServer *MockServer, p bool, q string, namedArgs map[string]value.Value, positionalArgs []value.Value,
	namespace string, scan_level datastore.ScanConsistency) *RunResult {

	var metrics value.Tristate
	scanConfiguration := &scanConfigImpl{scan_level: scan_level}

	pretty := value.TRUE
	if !p {
		pretty = value.FALSE
	}

	mr := &MockResponse{
		results: []interface{}{}, warnings: []errors.Error{}, done: make(chan bool),
	}
	query := &MockQuery{
		response: mr,
	}
	server.NewBaseRequest(&query.BaseRequest)
	query.SetStatement(q)
	query.SetNamedArgs(namedArgs)
	query.SetPositionalArgs(positionalArgs)
	query.SetNamespace(namespace)
	query.SetReadonly(value.FALSE)
	query.SetMetrics(metrics)
	query.SetSignature(value.TRUE)
	query.SetPretty(pretty)
	query.SetScanConfiguration(scanConfiguration)
	query.SetCredentials(_ALL_USERS)
	query.SetMemoryQuota(util.GiB * 256) // on but no practical limit; to catch "underflow" problems

	defer mockServer.doStats(query)

	if !mockServer.server.ServiceRequest(query) {
		return &RunResult{nil, nil, errors.NewError(nil, "Query timed out"), -1}
	}

	// wait till all the results are ready
	<-mr.done
	return &RunResult{mr.results, query.Warnings(), mr.err, mr.sortCount}
}

func Start(site, pool, namespace string) *MockServer {

	mockServer := &MockServer{}
	ds, err := resolver.NewDatastore(site + pool)
	if err != nil {
		logging.Errorf("%v", err.Error())
		os.Exit(1)
	}
	datastore.SetDatastore(ds)

	acctstore, err := acct_resolver.NewAcctstore("stub:")
	if err != nil {
		logging.Errorf("Could not connect to acctstore: %v", err)
	}

	sys, err := system.NewDatastore(ds, acctstore, true)
	if err != nil {
		logging.Errorf("%v", err.Error())
		os.Exit(1)
	}
	datastore.SetSystemstore(sys)

	configstore, err := config_resolver.NewConfigstore("stub:", "")
	if err != nil {
		logging.Errorf("Could not connect to configstore: %v", err)
	}

	// Start the completed requests log - keep it small and busy
	server.RequestsInit(0, 8, 10)

	// Start the prepared statement cache
	prepareds.PreparedsInit(1024)

	// Start the UDF cache
	functions.FunctionsInit(1024, storage.UseSystemStorage)

	srv, err := server.NewServer(ds, sys, configstore, acctstore, namespace,
		false, 10, 10, 4, 4, 0, 0, false, false, false, true,
		server.ProfOff, false, nil)
	if err != nil {
		logging.Errorf("%v", err.Error())
		os.Exit(1)
	}
	server.SetActives(http.NewActiveRequests(srv))
	prepareds.PreparedsReprepareInit(ds, sys)
	constructor.Init(nil, 6, "")
	knowledge.Init()

	srv.SetKeepAlive(1 << 10)
	srv.SetMaxIndexAPI(datastore.INDEX_API_MAX)

	settings.InitSettings()

	mockServer.server = srv
	mockServer.acctstore = acctstore
	mockServer.dstore = ds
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

func FtestCaseFile(fname string, qc *MockServer, namespace string) (fin_stmt string, errstring error) {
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

		v, ok := c["preStatements"]
		if ok {
			preStatements := v.(string)
			pr := Run(qc, true, preStatements, nil, nil, namespace)
			if pr.Err != nil {
				errstring = go_er.New(fmt.Sprintf("preStatements resulted in error: %v\n      file: %v\n     index: %v%s",
					pr.Err, ffname, i, findIndex(b, i)))
				return
			}
		}

		var namedArgs map[string]value.Value
		var positionalArgs value.Values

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

		unbounded := false
		if ub, ok3 := c["unbounded"]; ok3 {
			if ubv, ok4 := ub.(bool); ok4 {
				unbounded = ubv
			}
		}
		/* Handles all queries to be run against CBServer and Datastore */
		v, ok = c["statements"]
		if !ok || v == nil {
			errstring = go_er.New(fmt.Sprintf("missing statements for case file: %v, index: %v%s", ffname, i, findIndex(b, i)))
			return
		}
		statements := v.(string)
		//t.Logf("  %d: %v\n", i, statements)
		fin_stmt = strconv.Itoa(i) + ": " + statements
		var rr *RunResult
		if unbounded {
			rr = RunUnbounded(qc, true, statements, namedArgs, positionalArgs, namespace)
		} else {
			rr = Run(qc, true, statements, namedArgs, positionalArgs, namespace)
		}

		errCodeExpected := int(0)
		errExpected := ""
		warnCodeExpected := int(0)
		warnExpected := ""

		v, ok = c["postStatements"]
		if ok {
			postStatements := v.(string)
			pr := Run(qc, true, postStatements, nil, nil, namespace)
			if pr.Err != nil {
				errstring = go_er.New(fmt.Sprintf("postStatements resulted in error: %v\n     file: %v\n     index: %v%s\n\n",
					pr.Err, ffname, i, findIndex(b, i)))
				return
			}
		}

		v, ok = c["matchStatements"]
		if ok {
			matchStatements := v.(string)
			mr := Run(qc, true, matchStatements, nil, nil, namespace)
			if !reflect.DeepEqual(rr.Err, mr.Err) {
				errstring = go_er.New(fmt.Sprintf("errors don't match\n  actual: %#v\nexpected: %#v\n"+
					"      file: %v\n     index: %v%s\n\n",
					rr.Err, mr.Err, ffname, i, findIndex(b, i)))
				return
			}
			doResultsMatch(rr.Results, mr.Results, fname, i, b, matchStatements)
		}

		v, ok = c["error"]
		if ok {
			errExpected = v.(string)
		}

		v, ok = c["warning"]
		if ok {
			warnExpected = v.(string)
		}

		if v, ok = c["errorCode"]; ok {
			errCodeExpectedf, _ := v.(float64)
			errCodeExpected = int(errCodeExpectedf)
		}

		if v, ok = c["warningCode"]; ok {
			warnCodeExpectedf, _ := v.(float64)
			warnCodeExpected = int(warnCodeExpectedf)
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
					break
				}
			}
			if !found {
				if warnExpected != "" {
					errstring = go_er.New(fmt.Sprintf("Missing expected warning: %s\n"+
						"      file: %v\n     index: %v%s\n\n", warnExpected, ffname, i, findIndex(b, i)))
				} else {
					errstring = go_er.New(fmt.Sprintf("Missing expected warning: %v\n"+
						"      file: %v\n     index: %v%s\n\n", warnCodeExpected, ffname, i, findIndex(b, i)))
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
				for i, _ := range rr.Results {
					newResults[i] = make(map[string]interface{}, len(accept.([]interface{})))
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
				for i, _ := range rr.Results {
					newResults[i] = make(map[string]interface{}, 1)
				}
				addResultsEntry(newResults, rr.Results, accept)
			}
			rr.Results = newResults
		}

		v, ok = c["results"]
		if ok {
			resultsExpected := v.([]interface{})
			okres := doResultsMatch(rr.Results, resultsExpected, fname, i, b, statements)
			if okres != nil {
				errstring = okres
				return
			}
		}
	}
	return fin_stmt, nil
}

/*
Matches expected results with the results obtained by
running the queries.
*/
func doResultsMatch(resultsActual, resultsExpected []interface{}, fname string, i int, content []byte, s string) (errstring error) {
	ffname, e := filepath.Abs(fname)
	if e != nil {
		ffname = fname
	}
	if len(resultsActual) != len(resultsExpected) {
		errstring = go_er.New(fmt.Sprintf("results length doesn't match; expected %v have %v\n%v\n"+
			"statement: %v\n     file: %v    index: %v%s\n\n",
			len(resultsExpected), len(resultsActual),
			diff(resultsExpected, resultsActual), s, ffname, i, findIndex(content, i)))
		return
	}

	if !reflect.DeepEqual(resultsActual, resultsExpected) {
		errstring = go_er.New(fmt.Sprintf("results don't match\n%v\n"+
			"statement: %v\n     file: %v\n    index: %v%s\n\n",
			diff(resultsExpected, resultsActual), s, ffname, i, findIndex(content, i)))
		return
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
