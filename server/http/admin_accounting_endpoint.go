//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package http

import (
	"bytes"
	"encoding/base64"
	go_errors "errors"
	"fmt"
	"io"
	"io/ioutil"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	json "github.com/couchbase/go_json"
	"github.com/couchbase/query/accounting"
	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/audit"
	"github.com/couchbase/query/aus"
	"github.com/couchbase/query/auth"
	"github.com/couchbase/query/datastore"
	dictionary "github.com/couchbase/query/datastore/couchbase"
	"github.com/couchbase/query/distributed"
	"github.com/couchbase/query/encryption"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/ffdc"
	"github.com/couchbase/query/functions"
	functionsBridge "github.com/couchbase/query/functions/bridge"
	functionsResolver "github.com/couchbase/query/functions/resolver"
	functionsStorage "github.com/couchbase/query/functions/storage"
	"github.com/couchbase/query/logging"
	"github.com/couchbase/query/memory"
	"github.com/couchbase/query/natural"
	"github.com/couchbase/query/natural/knowledge"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/prepareds"
	"github.com/couchbase/query/primitives/couchbase"
	"github.com/couchbase/query/sanitizer"
	"github.com/couchbase/query/scheduler"
	"github.com/couchbase/query/sequences"
	"github.com/couchbase/query/server"
	"github.com/couchbase/query/server/http/router"
	"github.com/couchbase/query/settings"
	"github.com/couchbase/query/system"
	"github.com/couchbase/query/tenant"
	"github.com/couchbase/query/transactions"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
	"github.com/golang/snappy"
)

const (
	accountingPrefix     = adminPrefix + "/stats"
	vitalsPrefix         = adminPrefix + "/vitals"
	preparedsPrefix      = adminPrefix + "/prepareds"
	requestsPrefix       = adminPrefix + "/active_requests"
	completedsPrefix     = adminPrefix + "/completed_requests"
	functionsPrefix      = adminPrefix + "/functions_cache"
	dictionaryPrefix     = adminPrefix + "/dictionary_cache"
	tasksPrefix          = adminPrefix + "/tasks_cache"
	indexesPrefix        = adminPrefix + "/indexes"
	expvarsRoute         = "/debug/vars"
	prometheusLow        = "/_prometheusMetrics"
	prometheusHigh       = "/_prometheusMetricsHigh"
	transactionsPrefix   = adminPrefix + "/transactions"
	backupPrefix         = "/api/v1"
	sequencesPrefix      = adminPrefix + "/sequences_cache"
	encryptionKeysPrefix = adminPrefix + "/encryption_at_rest"
)

// MB-75645: internal, cached plans replaced by restored saved plans (see evictRestoredPlans())
const preparedsRestoredPrefix = adminPrefix + "/prepareds_restored"

func expvarsHandler(w http.ResponseWriter, req *http.Request) {
	// Do not audit directly.
	// Will be handled and audited by /admin/stats auditing.
	http.Redirect(w, req, accountingPrefix, http.StatusFound)
}

func (this *HttpEndpoint) registerAccountingHandlers() {
	statsHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doStats, false)
	}
	statHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doStat, false)
	}
	notFoundHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doNotFound, false)
	}
	vitalsHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doVitals, false)
	}
	preparedHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doPrepared, false)
	}
	preparedsHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doPrepareds, false)
	}
	preparedsRestoredHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doPreparedsRestored, false)
	}
	requestsHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doActiveRequests, false)
	}
	requestHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doActiveRequest, false)
	}
	completedsHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doCompletedRequests, false)
	}
	completedHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doCompletedRequest, false)
	}
	preparedIndexHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doPreparedIndex, false)
	}
	requestIndexHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doRequestIndex, false)
	}
	completedIndexHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doCompletedIndex, false)
	}
	functionsIndexHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doFunctionsIndex, false)
	}
	functionHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doFunction, false)
	}
	functionsHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doFunctions, false)
	}
	dictionaryIndexHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doDictionaryIndex, false)
	}
	dictionaryEntryHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doDictionaryEntry, false)
	}
	dictionaryHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doDictionary, false)
	}
	tasksIndexHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doTasksIndex, false)
	}
	taskHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doTask, false)
	}

	completedHistoryHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doCompletedRequestHistory, false)
	}
	completedsHistoryIndexHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doCompletedHistoryIndex, false)
	}

	tasksHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doTasks, false)
	}

	prometheusLowHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doPrometheusLow, false)
	}

	transactionsIndexHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doTransactionsIndex, false)
	}
	transactionHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doTransaction, false)
	}
	transactionsHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doTransactions, false)
	}
	globalBackupHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doGlobalBackup, true)
	}
	bucketBackupHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doBucketBackup, true)
	}
	forceGCHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doForceGC, false)
	}
	manualFFDCHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doManualFFDC, false)
	}
	logHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doLog, false)
	}
	sequenceIndexHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doSequenceIndex, false)
	}
	sequenceHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doSequence, false)
	}
	migrationHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doMigration, false)
	}
	naturalIndexHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doNaturalChatIndex, false)
	}
	naturalHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doNaturalChats, false)
	}
	encryptionKeysHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doEncryption, false)
	}
	catalogsHandler := func(w http.ResponseWriter, req *http.Request) {
		this.wrapAPI(w, req, doCatalogs, false)
	}
	routeMap := map[string]struct {
		handler handlerFunc
		methods []string
	}{
		accountingPrefix:             {handler: statsHandler, methods: []string{"GET"}},
		accountingPrefix + "/{stat}": {handler: statHandler, methods: []string{"GET", "DELETE"}},
		vitalsPrefix:                 {handler: vitalsHandler, methods: []string{"GET"}},

		preparedsPrefix:             {handler: preparedsHandler, methods: []string{"GET", "POST"}},
		preparedsPrefix + "/{name}": {handler: preparedHandler, methods: []string{"GET", "POST", "DELETE", "PUT", "PATCH"}},
		preparedsRestoredPrefix:     {handler: preparedsRestoredHandler, methods: []string{"POST"}},

		requestsPrefix:                        {handler: requestsHandler, methods: []string{"GET", "POST"}},
		requestsPrefix + "/{request}":         {handler: requestHandler, methods: []string{"GET", "POST", "DELETE"}},
		completedsPrefix:                      {handler: completedsHandler, methods: []string{"GET", "POST"}},
		completedsPrefix + "/{request}":       {handler: completedHandler, methods: []string{"GET", "POST", "DELETE"}},
		functionsPrefix:                       {handler: functionsHandler, methods: []string{"GET"}},
		functionsPrefix + "/{name}":           {handler: functionHandler, methods: []string{"GET", "POST", "DELETE"}},
		dictionaryPrefix:                      {handler: dictionaryHandler, methods: []string{"GET"}},
		dictionaryPrefix + "/{name}":          {handler: dictionaryEntryHandler, methods: []string{"GET", "POST", "DELETE"}},
		tasksPrefix:                           {handler: tasksHandler, methods: []string{"GET"}},
		tasksPrefix + "/{name}":               {handler: taskHandler, methods: []string{"GET", "POST", "DELETE"}},
		transactionsPrefix:                    {handler: transactionsHandler, methods: []string{"GET"}},
		transactionsPrefix + "/{txid}":        {handler: transactionHandler, methods: []string{"GET", "POST", "DELETE"}},
		indexesPrefix + "/prepareds":          {handler: preparedIndexHandler, methods: []string{"GET"}},
		indexesPrefix + "/active_requests":    {handler: requestIndexHandler, methods: []string{"GET"}},
		indexesPrefix + "/completed_requests": {handler: completedIndexHandler, methods: []string{"GET"}},
		indexesPrefix + "/functions_cache":    {handler: functionsIndexHandler, methods: []string{"GET"}},
		indexesPrefix + "/dictionary_cache":   {handler: dictionaryIndexHandler, methods: []string{"GET"}},
		indexesPrefix + "/tasks_cache":        {handler: tasksIndexHandler, methods: []string{"GET"}},
		prometheusLow:                         {handler: prometheusLowHandler, methods: []string{"GET"}},
		indexesPrefix + "/transactions":       {handler: transactionsIndexHandler, methods: []string{"GET"}},

		completedsPrefix + "_history/{request}":       {handler: completedHistoryHandler, methods: []string{"GET"}},
		indexesPrefix + "/completed_requests_history": {handler: completedsHistoryIndexHandler, methods: []string{"GET"}},

		backupPrefix + "/backup":                 {handler: globalBackupHandler, methods: []string{"GET", "POST"}},
		backupPrefix + "/bucket/{bucket}/backup": {handler: bucketBackupHandler, methods: []string{"GET", "POST"}},

		adminPrefix + "/gc":                     {handler: forceGCHandler, methods: []string{"GET", "POST"}},
		adminPrefix + "/ffdc":                   {handler: manualFFDCHandler, methods: []string{"POST"}},
		adminPrefix + "/log/{file}":             {handler: logHandler, methods: []string{"GET"}},
		adminPrefix + "/log/stream/{file}":      {handler: logHandler, methods: []string{"GET"}},
		indexesPrefix + "/sequences":            {handler: sequenceIndexHandler, methods: []string{"GET"}},
		sequencesPrefix + "/{name}":             {handler: sequenceHandler, methods: []string{"GET"}},
		adminPrefix + "/migration":              {handler: migrationHandler, methods: []string{"DELETE"}},
		indexesPrefix + "/natural_chats":        {handler: naturalIndexHandler, methods: []string{"GET"}},
		adminPrefix + "/natural_chats/{chatId}": {handler: naturalHandler, methods: []string{"GET", "DELETE", "PATCH"}},
		encryptionKeysPrefix:                    {handler: encryptionKeysHandler, methods: []string{"GET"}},
		adminPrefix + "/catalogs":               {handler: catalogsHandler, methods: []string{"GET"}},
	}

	for route, h := range routeMap {
		this.router.Map(route, h.handler, h.methods...)
	}

	// prometheus is a special case, as it may be handled by the tenant code
	if !tenant.IsServerless() {
		prometheusHighHandler := func(w http.ResponseWriter, req *http.Request) {
			this.wrapAPI(w, req, doEmpty, false)
		}
		this.router.Map(prometheusHigh, prometheusHighHandler, "GET")
	}

	this.router.Map(expvarsRoute, expvarsHandler, "GET")

	this.router.SetNotFoundHandler(notFoundHandler)
}

func doStats(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_STATS

	switch req.Method {
	case "GET":
		err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:stats", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}
		if isInternal {
			af.EventTypeId = audit.API_DO_NOT_AUDIT
		}
		acctStore := endpoint.server.AccountingStore()
		reg := acctStore.MetricRegistry()
		stats := make(map[string]interface{})
		for name, metric := range reg.Counters() {
			addMetricData(name, stats, getMetricData(metric, true))
		}
		for name, metric := range reg.Gauges() {
			addMetricData(name, stats, getMetricData(metric, true))
		}
		for name, metric := range reg.Timers() {
			addMetricData(name, stats, getMetricData(metric, true))
		}
		for name, metric := range reg.Meters() {
			addMetricData(name, stats, getMetricData(metric, true))
		}
		for name, metric := range reg.Histograms() {
			addMetricData(name, stats, getMetricData(metric, true))
		}
		for name := range localData {
			addMetricData(name, stats, getLocalData(endpoint.server, name))
		}
		return stats, nil
	default:
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func addMetricData(name string, stats map[string]interface{}, metrics map[string]interface{}) {
	for metric_type, metric_value := range metrics {

		// MB-20521 avoid buffers that are reused
		stats[name+"."+metric_type] = metric_value
	}
}

func doStat(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	_, name := router.RequestValue(req, "stat")
	acctStore := endpoint.server.AccountingStore()
	reg := acctStore.MetricRegistry()

	af.EventTypeId = audit.API_ADMIN_STATS
	af.Stat = name

	switch req.Method {
	case "GET":
		err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:stats", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}
		if isInternal {
			af.EventTypeId = audit.API_DO_NOT_AUDIT
		}

		if isLocal(name) {
			return getLocalData(endpoint.server, name), nil
		} else {
			metric := reg.Get(name)
			if metric != nil {
				return getMetricData(metric, true), nil
			} else {
				return nil, nil
			}
		}
	case "DELETE":
		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:stats", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}

		return nil, reg.Unregister(name)
	default:
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func doPrometheusLow(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_DO_NOT_AUDIT
	err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("", auth.PRIV_QUERY_STATS), req, nil)
	if err != nil {
		return nil, err
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	acctStore := endpoint.server.AccountingStore()
	reg := acctStore.MetricRegistry()
	for name, metric := range reg.Counters() {
		w.Write([]byte("# TYPE n1ql_" + name + " counter\n"))
		w.Write([]byte("n1ql_" + name + " "))
		w.Write([]byte(fmt.Sprintf("%v\n", metric.Count())))
	}
	for name, metric := range reg.Gauges() {
		w.Write([]byte("# TYPE n1ql_" + name + " gauge\n"))
		w.Write([]byte("n1ql_" + name + " "))
		w.Write([]byte(fmt.Sprintf("%v\n", metric.Value())))
	}

	for name, metric := range reg.Timers() {
		for mn, mv := range getMetricData(metric, false) {
			w.Write([]byte("# TYPE n1ql_" + name + "_" + mn + " gauge\n"))
			w.Write([]byte("n1ql_" + name + "_" + mn + " "))
			w.Write([]byte(fmt.Sprintf("%v\n", mv)))
		}
	}

	for name, metric := range localData {
		w.Write([]byte("# TYPE n1ql_" + name + " " + metric + "\n"))
		w.Write([]byte("n1ql_" + name + " "))
		w.Write([]byte(fmt.Sprintf("%v\n", localValue(endpoint.server, name))))
	}

	bName := "bucket"
	if tenant.IsServerless() {
		w.Write([]byte("# TYPE n1ql_tenant_memory gauge\n"))
		tenant.Foreach(func(n string, m memory.MemoryManager) {
			w.Write([]byte("n1ql_tenant_memory{bucket=\"" + n + "\"} "))
			w.Write([]byte(fmt.Sprintf("%v\n", m.AllocatedMemory())))
		})
		bName = "tenant"
	}
	store, ok := datastore.GetDatastore().(datastore.Datastore2)
	if ok {
		nBuckets := 0
		store.ForeachBucket(func(b datastore.ExtendedBucket) {
			nBuckets++
		})

		if nBuckets > 0 {
			bucketStats := make(map[string]map[string]interface{}, nBuckets)
			var referenceBucketStats map[string]interface{}

			store.ForeachBucket(func(b datastore.ExtendedBucket) {
				stats := b.GetIOStats(false, true, true, tenant.IsServerless(), false)
				bucketStats[b.Name()] = stats

				/*
					Since the map of a bucket's stats is obtained by calling GetIOStats() with the 'all' parameter set to true,
					all bucket stat names are returned regardless of their value.  We later use the first bucket stat's map as
					reference to obtain the bucket stat names by iterating over the keys of this map
				*/
				if referenceBucketStats == nil {
					referenceBucketStats = stats
				}
			})

			// Group the bucket stats by the name of the metric
			prefix := "n1ql_" + bName + "_"
			for stat := range referenceBucketStats {
				metricName := prefix + stat
				w.Write([]byte("# TYPE " + metricName + " gauge\n"))

				for bucket, stats := range bucketStats {
					if val, ok := stats[stat]; ok {
						w.Write([]byte(metricName + "{bucket=\"" + bucket + "\"} "))
						w.Write([]byte(fmt.Sprintf("%v\n", val)))
					}
				}
			}
		}
	}

	return textPlain(""), nil
}

func doEmpty(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_DO_NOT_AUDIT
	err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("", auth.PRIV_QUERY_STATS), req, nil)
	if err != nil {
		return nil, err
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	return textPlain(""), nil
}

func doNotFound(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	accounting.UpdateCounter(accounting.INVALID_REQUESTS)
	return nil, nil
}

func doVitals(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	rv interface{}, err errors.Error) {

	defer func() {
		e := recover()
		if e != nil {
			rv = map[string]interface{}{"failed": "Changing structure forced command termination"}
			err = errors.NewServiceErrorBadValue(go_errors.New(fmt.Sprintf("%v", e)), "vitals")
		}
	}()

	v := req.FormValue("debug")
	dbg, _ := strconv.ParseBool(v)
	af.EventTypeId = audit.API_ADMIN_VITALS
	switch req.Method {
	case "GET":
		err, _ = endpoint.verifyCredentialsFromRequest(getPrivileges("system:vitals", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}
		acctStore := endpoint.server.AccountingStore()
		durStyle, _ := util.IsDurationStyle(req.FormValue("duration_style"))
		rvm, err := acctStore.Vitals(true, durStyle)
		if dbg && err == nil {
			store := datastore.GetDatastore()
			if store != nil {
				if ds2, ok := store.(datastore.Datastore2); ok {
					debug := make(map[string]interface{})
					ds2.ForeachBucket(func(b datastore.ExtendedBucket) {
						debug[b.Name()] = b
					})
					rvm["debug"] = debug
				} else {
					rvm["debug"] = "No Datastore2 interface"
				}
			} else {
				rvm["debug"] = "Failed to get datastore."
			}
		}
		return rvm, err
	default:
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func CaptureVitals(endpoint *HttpEndpoint, w io.Writer) error {
	acctStore := endpoint.server.AccountingStore()
	var err error
	var v map[string]interface{}
	v, err = acctStore.Vitals(false, util.SECONDS)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	err = json.MarshalNoEscapeToBuffer(v, &buf)
	if err == nil {
		_, err = buf.WriteTo(w)
	}
	return err
}

func (endpoint *HttpEndpoint) getCredentialsFromRequest(ds datastore.Datastore, req *http.Request) *auth.Credentials {
	creds := auth.NewCredentials()
	creds.HttpRequest = req
	return creds
}

func (endpoint *HttpEndpoint) getImpersonate(req *http.Request) (string, errors.Error) {
	return req.FormValue("impersonate"), nil
}

// Authenticates a request to the active_requests endpoints and returns the user whose requests it can access
// ("" for all requests), and whether it was sent from the internal Query service user.
// Users with PRIV_SYSTEM_READ, including the internal user remote nodes use for system:active_requests,
// are not restricted, and impersonate restricts them to the requests of the given user.
// Any other authenticated user can only access their own requests, and impersonate is ignored.
func (endpoint *HttpEndpoint) activeRequestsUser(req *http.Request, af *audit.ApiAuditFields) (string, bool, errors.Error) {

	// no privileges to check: this only authenticates
	creds, err, isInternal := endpoint.verifyCredsFromRequest(auth.NewPrivileges(), req, af)
	if err == nil && len(creds.AuthenticatedUsers) == 0 {

		// nobody was authenticated (no or wrong credentials): apply the check these endpoints made before.
		// It fails on a cluster, and passes only on datastores that don't authenticate (file, mock, or cbauth
		// not initialized), which were open before too. Without it, the caller would get an empty result
		// rather than an authentication error.
		err = datastore.GetDatastore().Authorize(getPrivileges("system:active_requests", auth.PRIV_SYSTEM_READ), creds)
	}
	if err != nil {
		return "", false, err
	}
	userName, err := datastore.SystemReadUser(creds)
	if err != nil {
		return "", false, err
	}
	if userName == "" {
		userName, err = endpoint.getImpersonate(req)
	}
	return userName, isInternal, err
}

// TODO this needs to be expanded when we support multiple tenants per each user
func (endpoint *HttpEndpoint) getImpersonateBucket(req *http.Request) (string, string, errors.Error) {
	impersonate := req.FormValue("impersonate")
	if len(impersonate) > 0 {
		userName, domain := datastore.DecodeName(impersonate)
		buckets := datastore.GetImpersonateBuckets(userName, domain)
		if len(buckets) > 0 {
			return impersonate, buckets[0], nil
		}

		return impersonate, "", nil
	}
	return "", "", nil
}

func (endpoint *HttpEndpoint) Authorize(req *http.Request) errors.Error {
	ds := datastore.GetDatastore()
	creds := endpoint.getCredentialsFromRequest(ds, req)
	privs := auth.NewPrivileges()
	privs.Add("", auth.PRIV_QUERY_STATS, auth.PRIV_PROPS_NONE)
	err := ds.Authorize(privs, creds)
	return err
}

func (endpoint *HttpEndpoint) verifyCredsFromRequest(privileges *auth.Privileges, req *http.Request,
	af *audit.ApiAuditFields) (*auth.Credentials, errors.Error, bool) {

	ds := datastore.GetDatastore()
	creds := endpoint.getCredentialsFromRequest(ds, req)

	err := ds.Authorize(privileges, creds)

	users := datastore.CredsArray(creds)
	if af != nil {
		af.Users = users
	}

	if len(users) > 0 {
		return creds, err, checkInternalQueryUser(users[0], req)
	}

	return creds, err, false
}

// Authenticates and authorizes a request.
// Returns if the request was sent from the internal Query service user.
func (endpoint *HttpEndpoint) verifyCredentialsFromRequest(privileges *auth.Privileges, req *http.Request,
	af *audit.ApiAuditFields) (errors.Error, bool) {

	_, err, isInternal := endpoint.verifyCredsFromRequest(privileges, req, af)
	return err, isInternal
}

func getPrivileges(target string, priv auth.Privilege) *auth.Privileges {
	privs := auth.NewPrivileges()
	privs.Add(target, priv, auth.PRIV_PROPS_NONE)
	return privs
}

// Checks if the request is from the internal Query service user by checking the username and user agent in the request
func checkInternalQueryUser(username string, req *http.Request) bool {
	if req.UserAgent() == couchbase.USER_AGENT && auth.IsUsernameInternal(username) {
		return true
	}

	return false
}

func doRedact(req *http.Request) bool {
	val := req.FormValue("redact")
	r, _ := strconv.ParseBool(val)
	return r
}

func doPrepared(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	any, errors.Error) {

	_, name := router.RequestValue(req, "name")

	af.EventTypeId = audit.API_ADMIN_PREPAREDS
	af.Name = name

	if req.Method == "DELETE" {
		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:prepareds", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}
		err = prepareds.DeletePreparedFunc(name, func(e *prepareds.CacheEntry) bool {

			// for serverless user access, we treat entries not owned by the user as not existent
			userName, tenantName, err1 := endpoint.getImpersonateBucket(req)
			return err1 == nil && (userName == "" || e.Prepared.Tenant() == tenantName)
		})
		if err != nil {
			return nil, err
		}
		return true, nil
	} else if req.Method == "PUT" {
		body, err1 := ioutil.ReadAll(req.Body)
		defer req.Body.Close()

		// http.BasicAuth eats the body, so verify credentials after getting the body.
		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:prepareds", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}

		if err1 != nil {
			return nil, errors.NewAdminBodyError(err1)
		}

		err = prepareds.AddDistributedPrepared(name, string(body), settings.GetPlanStabilityMode(),
			settings.GetPlanStabilityErrorPolicy(), logging.NULL_LOG)
		if err != nil {
			return nil, err
		}
		return "", nil
	} else if req.Method == "GET" || req.Method == "POST" {
		err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:prepareds", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}
		if isInternal {
			// Do not audit internal requests. They are an internal API used
			// only for queries to system:prepareds, and would cause too
			// many log messages to be generated.
			af.EventTypeId = audit.API_DO_NOT_AUDIT
		}

		durStyle, _ := util.IsDurationStyle(req.FormValue("duration_style"))
		profiling := req.Method == "POST"
		var res any
		prepareds.PreparedDo(name, func(entry *prepareds.CacheEntry) {
			// for serverless user access, we treat entries not owned by the user as not existent
			userName, tenantName, err1 := endpoint.getImpersonateBucket(req)
			if err1 != nil || (userName != "" && entry.Prepared.Tenant() != tenantName) {
				return
			}
			item := preparedWorkHorse(entry, profiling, doRedact(req), durStyle)
			// the other query nodes load the encoded plan
			if !isInternal || profiling {
				prepareds.RedactSensitive(item, entry.Prepared.Type(), entry.Prepared.Text(), doRedact(req))
			}
			if isInternal {
				// for system:prepareds on the other node, which removes it
				item["reqType"] = entry.Prepared.Type()
			}
			res = item
		})
		return res, nil
	} else if req.Method == "PATCH" {
		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:prepareds", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}
		found := false
		prepareds.PreparedDo(name, func(entry *prepareds.CacheEntry) {
			userName, tenantName, err1 := endpoint.getImpersonateBucket(req)
			if err1 == nil && (userName == "" || entry.Prepared.Tenant() == tenantName) {
				entry.Prepared.SetPreparedTime(time.Time{})
				found = true
			}
		})

		// as for DELETE, fail for an entry that is not there (or not the user's), so that the node that sent
		// the PATCH doesn't count it as updated
		if !found {
			return nil, errors.NewNoSuchPreparedError(name)
		}
		return true, nil
	} else {
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func preparedWorkHorse(entry *prepareds.CacheEntry, profiling bool, redact bool, durStyle util.DurationStyle) map[string]interface{} {
	itemMap := map[string]interface{}{
		"name":            entry.Prepared.Name(),
		"uses":            entry.Uses,
		"indexApiVersion": entry.Prepared.IndexApiVersion(),
		"featureControls": entry.Prepared.FeatureControls(),
	}
	if text := entry.Prepared.Text(); text != "" {
		if !redact {
			itemMap["statement"] = text
		} else {
			sanstmt, _, err := sanitizer.SanitizeStatement(text, entry.Prepared.Namespace(), entry.Prepared.QueryContext(), false, false)
			if err == nil {
				itemMap["sanitized_statement"] = sanstmt
			} else {
				itemMap["statement"] = util.Redacted(text, true)
			}
		}
	}
	if entry.Prepared.AutoPrepared() {
		itemMap["autoPrepared"] = true
	}
	if entry.Prepared.QueryContext() != "" {
		itemMap["queryContext"] = entry.Prepared.QueryContext()
	}
	if entry.Prepared.EncodedPlan() != "" {
		itemMap["encoded_plan"] = entry.Prepared.EncodedPlan()
	}
	if entry.Prepared.OptimHints() != nil {
		itemMap["optimizer_hints"] = value.NewMarshalledValue(entry.Prepared.OptimHints())
	}
	if entry.Prepared.Persist() {
		itemMap["persist"] = entry.Prepared.Persist()
	}
	if entry.Prepared.AdHoc() {
		itemMap["adHocStatement"] = entry.Prepared.AdHoc()
	}
	if entry.Prepared.HasFatalError() {
		itemMap["verificationFatalError"] = entry.Prepared.HasFatalError()
	} else if entry.Prepared.ErrorCount() != 0 {
		itemMap["verificationErrorCount"] = entry.Prepared.ErrorCount()
	}
	if ksRefs := entry.Prepared.GetKeyspaceReferences(); len(ksRefs) > 0 {
		keyspaceRefs := make([]interface{}, len(ksRefs))
		for i := range ksRefs {
			keyspaceRefs[i] = ksRefs[i]
		}
		itemMap["keyspaceReferences"] = keyspaceRefs
	}

	isks := entry.Prepared.IndexScanKeyspaces()
	if len(isks) > 0 {
		itemMap["indexScanKeyspaces"] = isks
	}
	if entry.Prepared.IsInlineUdf() {
		itemMap["inlineUDF"] = entry.Prepared.IsInlineUdf()
	} else {
		txPrepareds, txPlans := entry.Prepared.TxPrepared()
		if len(txPrepareds) > 0 {
			itemMap["txPrepareds"] = txPrepareds
		}
		if profiling {
			// meta().plan now contains a "plan" object and a "~subqueries" object
			metaPlan := make(map[string]interface{}, 2)
			metaPlan["plan"] = entry.Prepared.Operator
			sqPlans := entry.Prepared.GetSubqueryPlansEntry()
			if len(sqPlans) > 0 {
				// meta().subqueryPlans is left as is
				itemMap["subqueryPlans"] = sqPlans
				metaPlan["~subqueries"] = sqPlans
			}
			itemMap["plan"] = metaPlan
			if len(txPlans) > 0 {
				itemMap["txPlans"] = txPlans
			}
		}
	}
	if profiling {
		planVersion := entry.Prepared.PlanVersion()
		if planVersion >= util.MIN_PLAN_VERSION {
			itemMap["planVersion"] = planVersion
		}
	}

	if !entry.Prepared.PreparedTime().IsZero() {
		itemMap["planPreparedTime"] = entry.Prepared.PreparedTime().Format(util.DEFAULT_FORMAT)
	}

	if entry.Prepared.Users() != "" {
		itemMap["users"] = util.Redacted(entry.Prepared.Users(), redact)
	}
	if entry.Prepared.RemoteAddr() != "" {
		itemMap["remoteAddr"] = entry.Prepared.RemoteAddr()
	}
	if entry.Prepared.UserAgent() != "" {
		if entry.Prepared.Reprepared() {
			itemMap["creatingUserAgent"] = entry.Prepared.UserAgent()
		} else {
			itemMap["userAgent"] = entry.Prepared.UserAgent()
		}
	}

	// only give times for entries that have completed at least one execution
	if entry.Uses > 0 && entry.RequestTime > 0 {
		itemMap["lastUse"] = entry.LastUse.Format(util.DEFAULT_FORMAT)
		itemMap["avgElapsedTime"] = util.FormatDuration((time.Duration(entry.RequestTime) / time.Duration(entry.Uses)), durStyle)
		itemMap["avgServiceTime"] = util.FormatDuration((time.Duration(entry.ServiceTime) / time.Duration(entry.Uses)), durStyle)
		itemMap["minElapsedTime"] = util.FormatDuration(time.Duration(entry.MinRequestTime), durStyle)
		itemMap["minServiceTime"] = util.FormatDuration(time.Duration(entry.MinServiceTime), durStyle)
		itemMap["maxElapsedTime"] = util.FormatDuration(time.Duration(entry.MaxRequestTime), durStyle)
		itemMap["maxServiceTime"] = util.FormatDuration(time.Duration(entry.MaxServiceTime), durStyle)
	}
	return itemMap
}

func doPrepareds(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_PREPAREDS
	switch req.Method {
	case "GET", "POST":
		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:prepareds", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}

		numPrepareds := prepareds.CountPrepareds()
		data := make([]interface{}, 0, numPrepareds)
		profiling := req.Method == "POST"

		durStyle, _ := util.IsDurationStyle(req.FormValue("duration_style"))
		redact := doRedact(req)
		prepareds.PreparedsForeach(func(name string, d *prepareds.CacheEntry) bool {
			if !d.Prepared.Persist() && settings.IsPlanStabilityDisabled() {
				p := preparedWorkHorse(d, profiling, redact, durStyle)
				prepareds.RedactSensitive(p, d.Prepared.Type(), d.Prepared.Text(), redact)
				data = append(data, p)
			}
			return true
		}, nil)
		return data, nil

	default:
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func doFunction(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	_, name := router.RequestValue(req, "name")

	af.EventTypeId = audit.API_ADMIN_FUNCTIONS
	af.Name = name

	if req.Method == "DELETE" {
		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:functions_cache", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}
		functions.FunctionClear(name, nil)
		return true, nil
	} else if req.Method == "GET" || req.Method == "POST" {
		err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:functions_cache", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}
		if isInternal {
			// Do not audit internal requests. They are an internal API used
			// only for queries to system:functions_cache, and would cause too
			// many log messages to be generated.
			af.EventTypeId = audit.API_DO_NOT_AUDIT
		}

		var res interface{}

		durStyle, _ := util.IsDurationStyle(req.FormValue("duration_style"))
		functions.FunctionDo(name, func(entry *functions.FunctionEntry) {
			itemMap := map[string]interface{}{
				"uses": entry.Uses,
			}
			entry.Signature(itemMap)
			entry.Body(itemMap)

			// only give times for entries that have completed at least one execution
			if entry.Uses > 0 && entry.ServiceTime > 0 {
				itemMap["lastUse"] = entry.LastUse.Format(util.DEFAULT_FORMAT)
				itemMap["avgServiceTime"] =
					util.FormatDuration((time.Duration(entry.ServiceTime) / time.Duration(entry.Uses)), durStyle)
				itemMap["minServiceTime"] = util.FormatDuration(time.Duration(entry.MinServiceTime), durStyle)
				itemMap["maxServiceTime"] = util.FormatDuration(time.Duration(entry.MaxServiceTime), durStyle)
			}
			res = itemMap
		})
		return res, nil
	} else {
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func doFunctions(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_FUNCTIONS
	switch req.Method {
	case "GET":
		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:functions_cache", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}

		numFunctions := functions.CountFunctions()
		data := make([]map[string]interface{}, numFunctions)
		i := 0

		snapshot := func(name string, d *functions.FunctionEntry) bool {

			// FIXME quick hack to avoid overruns
			if i >= numFunctions {
				return false
			}
			data[i] = map[string]interface{}{}
			data[i]["uses"] = d.Uses
			d.Signature(data[i])
			d.Body(data[i])
			if d.Uses > 0 {
				data[i]["lastUse"] = d.LastUse.Format(util.DEFAULT_FORMAT)
			}
			i++
			return true
		}

		functions.FunctionsForeach(snapshot, nil)
		return data, nil

	default:
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func doDictionaryEntry(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	_, name := router.RequestValue(req, "name")

	af.EventTypeId = audit.API_ADMIN_DICTIONARY
	af.Name = name

	if req.Method == "DELETE" {
		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:dictionary_cache", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}
		dictionary.DropDictCacheEntry(name, true)
		return true, nil
	} else if req.Method == "GET" || req.Method == "POST" {
		err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:dictionary_cache", auth.PRIV_SYSTEM_READ),
			req, af)
		if err != nil {
			return nil, err
		}
		if isInternal {
			// Do not audit internal requests. They are an internal API used
			// only for queries to system:functions_cache, and would cause too
			// many log messages to be generated.
			af.EventTypeId = audit.API_DO_NOT_AUDIT
		}

		var res interface{}

		dictionary.DictCacheEntryDo(name, func(d interface{}) {
			entry := d.(dictionary.DictCacheEntry)

			itemMap := map[string]interface{}{}
			entry.Target(itemMap)
			entry.Dictionary(itemMap)
			res = itemMap
		})
		return res, nil
	} else {
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func doDictionary(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_DICTIONARY
	switch req.Method {
	case "GET":
		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:dictionary_cache", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}

		numKeyspaces := dictionary.CountDictCacheEntries()
		data := make([]map[string]interface{}, numKeyspaces)
		i := 0

		snapshot := func(name string, d interface{}) bool {

			// FIXME quick hack to avoid overruns
			if i >= numKeyspaces {
				return false
			}
			data[i] = map[string]interface{}{}
			entry := d.(dictionary.DictCacheEntry)
			entry.Target(data[i])
			entry.Dictionary(data[i])
			i++
			return true
		}

		dictionary.DictCacheEntriesForeach(snapshot, nil)
		return data, nil

	default:
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func doTask(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	_, name := router.RequestValue(req, "name")

	af.EventTypeId = audit.API_ADMIN_TASKS
	af.Name = name

	if req.Method == "DELETE" {
		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:tasks_cache", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}
		err = scheduler.DeleteTask(name)
		if err != nil {
			return nil, err
		}
		return true, nil
	} else if req.Method == "GET" || req.Method == "POST" {
		err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:tasks_cache", auth.PRIV_SYSTEM_READ),
			req, af)
		if err != nil {
			return nil, err
		}
		if isInternal {
			// Do not audit internal requests. They are an internal API used
			// only for queries to system:tasks_cache, and would cause too
			// many log messages to be generated.
			af.EventTypeId = audit.API_DO_NOT_AUDIT
		}

		var res interface{}
		durStyle, _ := util.IsDurationStyle(req.FormValue("duration_style"))

		scheduler.TaskDo(name, func(entry *scheduler.TaskEntry) {
			itemMap := map[string]interface{}{
				"class":        entry.Class,
				"subClass":     entry.SubClass,
				"name":         entry.Name,
				"id":           entry.Id,
				"state":        entry.State,
				"queryContext": entry.QueryContext,
				"submitTime":   entry.PostTime.Format(util.DEFAULT_FORMAT),
				"delay":        util.FormatDuration(entry.Delay, durStyle),
			}
			if entry.Results != nil {
				itemMap["results"] = entry.Results
			}
			if entry.Errors != nil {
				errors := make([]interface{}, 0, len(entry.Errors))
				for _, err := range entry.Errors {
					if err != nil {
						errors = append(errors, err.Object())
					}
				}
				itemMap["errors"] = errors
			}
			if !entry.StartTime.IsZero() {
				itemMap["startTime"] = entry.StartTime.Format(util.DEFAULT_FORMAT)
			}
			if !entry.EndTime.IsZero() {
				itemMap["stopTime"] = entry.EndTime.Format(util.DEFAULT_FORMAT)
			}
			if entry.Description != "" {
				itemMap["description"] = entry.Description
			}
			res = itemMap
		})
		return res, nil
	} else {
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func doTasks(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_TASKS
	switch req.Method {
	case "GET":
		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:tasks_cache", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}

		numTasks := scheduler.CountTasks()
		data := make([]map[string]interface{}, numTasks)
		i := 0

		durStyle, _ := util.IsDurationStyle(req.FormValue("duration_style"))
		snapshot := func(name string, d *scheduler.TaskEntry) bool {

			// FIXME quick hack to avoid overruns
			if i >= numTasks {
				return false
			}
			data[i] = map[string]interface{}{}
			data[i]["class"] = d.Class
			data[i]["subClass"] = d.SubClass
			data[i]["name"] = d.Name
			data[i]["id"] = d.Id
			data[i]["state"] = d.State
			data[i]["queryContext"] = d.QueryContext
			if d.Results != nil {
				data[i]["results"] = d.Results
			}
			if d.Errors != nil {
				errors := make([]interface{}, 0, len(d.Errors))
				for _, err := range d.Errors {
					if err != nil {
						errors = append(errors, err.Object())
					}
				}
				data[i]["errors"] = errors
			}
			data[i]["submitTime"] = d.PostTime.Format(util.DEFAULT_FORMAT)
			data[i]["delay"] = util.FormatDuration(d.Delay, durStyle)
			if !d.StartTime.IsZero() {
				data[i]["startTime"] = d.StartTime.Format(util.DEFAULT_FORMAT)
			}
			if !d.EndTime.IsZero() {
				data[i]["stopTime"] = d.EndTime.Format(util.DEFAULT_FORMAT)
			}
			if d.Description != "" {
				data[i]["description"] = d.Description
			}
			i++
			return true
		}

		scheduler.TasksForeach(snapshot, nil, scheduler.ALL_TASKS_CACHE)
		return data, nil

	default:
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func doGlobalBackup(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_BACKUP
	switch req.Method {
	case "GET":
		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("", auth.PRIV_BACKUP_CLUSTER), req, af)
		if err != nil {
			return nil, err
		}

		numFunctions, err1 := functionsStorage.Count("")
		if err1 != nil {
			return nil, errors.NewStorageAccessError("backup", err1)
		}
		data := make([]interface{}, 0, numFunctions)

		// this check doesn't force waiting if the migration is active
		version := dictionary.SupportedBackupVersion()
		if version == datastore.BACKUP_NOT_POSSIBLE {
			return nil, errors.NewBackupNotPossible()
		}

		snapshot := func(name string, v value.Value) error {
			path := algebra.ParsePath(name)
			if len(path) == 2 {
				data = append(data, v)
			}
			return nil
		}

		functionsStorage.Foreach("", snapshot)

		if version == datastore.BACKUP_VERSION_1 {
			// even though global functions aren't changed between v1 & v2, write a v1 header when v1 is indicated
			return makeBackupHeaderV1(data), nil
		} else if version == datastore.BACKUP_VERSION_2 {
			// write a v2 header when v2 is indicated
			return makeBackupHeaderV2(data, nil, nil), nil
		}
		awr := server.AwrCB.Config()

		// Backup global AUS settings
		var ausSettings map[string]interface{}
		if aus.Initialized() {
			var err errors.Error
			ausSettings, err = aus.FetchAus()
			if err != nil {
				ausSettings = nil
			}
		}

		if version == datastore.BACKUP_VERSION_3 {
			return makeBackupHeaderV3(data, nil, nil, awr, ausSettings, nil), nil
		}

		// Backup plan stability settings
		var planStabilitySetting map[string]interface{}
		if settings.PlanStabilityAvailable() {
			planStabilitySetting, err = settings.GetPlanStabilitySetting()
			if err != nil {
				planStabilitySetting = nil
			}
		}

		return makeBackupHeader(data, nil, nil, awr, ausSettings, nil, planStabilitySetting, nil, nil), nil

	case "POST":
		var iState json.IndexState

		// http.BasicAuth eats the body, so verify credentials after getting the body.
		bytes, e := ioutil.ReadAll(req.Body)
		defer req.Body.Close()
		if e != nil {
			return nil, errors.NewServiceErrorBadValue(go_errors.New("unable to read body of request"), "restore body")
		}

		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("", auth.PRIV_BACKUP_CLUSTER), req, af)
		if err != nil {
			return nil, err
		}

		// knowledge is always nil for the global header (see the GET case above); nothing to restore
		fns, _, _, awr, ausGlobal, _, planStabilitySetting, _, _, e := checkBackupHeader(bytes)
		if e != nil {
			return nil, errors.NewServiceErrorBadValue(e, "restore body")
		}

		// if it's not an array, we'll try a single function
		if fns[0] != '[' {
			err := doFunctionRestore(fns, 2, "", nil, nil, nil)
			if err != nil {
				return nil, err
			}
		}
		index := 0
		json.SetIndexState(&iState, fns)
		for {
			v, err := iState.FindIndex(index)
			if err != nil {
				iState.Release()
				return nil, errors.NewServiceErrorBadValue(err, "restore body")
			}
			if string(v) == "" {
				break
			}
			index++
			err1 := doFunctionRestore(v, 2, "", nil, nil, nil)
			if err1 != nil {
				iState.Release()
				return nil, err1
			}
		}
		iState.Release()

		if awr != nil { // non-nil if a suitable backup image version
			var m map[string]interface{}
			err1 := json.Unmarshal(awr, &m)
			if err1 != nil {
				return nil, errors.NewServiceErrorBadValue(err1, "restore AWR")
			}
			// Note: the "keyspace" is not remapped and has to be updated manually
			err1, _ = server.AwrCB.SetConfig(m, true)
			if err1 != nil {
				return nil, errors.NewServiceErrorBadValue(err1, "restore AWR")
			}
		}

		// Restore global AUS settings
		// ausGlobal is non-nil if a suitable backup image version
		if ausGlobal != nil {
			if !aus.Initialized() {
				logging.Errorf("AUS: Cannot restore global settings as the feature is not supported or not initialized." +
					" The feature is only available on Enterprise Edition clusters migrated to a supported version.")
			} else {
				var mAus map[string]interface{}
				err2 := json.Unmarshal(ausGlobal, &mAus)
				if err2 != nil {
					return nil, errors.NewServiceErrorBadValue(err2, "restore AUS")
				}

				err2, _ = aus.SetAus(mAus, true, true)
				if err2 != nil {
					return nil, errors.NewServiceErrorBadValue(err2, "restore AUS")
				}
			}
		}

		// Restore plan stability setting
		if planStabilitySetting != nil {
			if !settings.PlanStabilityAvailable() {
				logging.Errorf("Plan Stability: Cannot restore global settings as the feature is not supported." +
					" The feature is only available on Enterprise Edition clusters on a supported version.")
			} else {
				var psSetting map[string]interface{}
				err2 := json.Unmarshal(planStabilitySetting, &psSetting)
				if err2 != nil {
					return nil, errors.NewServiceErrorBadValue(err2, "restore Plan Stability Settings")
				}
				// requestId is only needed if we need to create QUERY_METADATA
				restored, err1 := settings.RestorePlanStabilitySetting("", psSetting)
				if err1 != nil {
					logging.Errorf("Error updating Plan Stability Setting: %v", err1)
					return nil, errors.NewServiceErrorBadValue(err1, "restore Plan Stability")
				}
				if !restored {
					// with the error policy: that alone may be what is not the default
					logging.Infof("Plan Stability: the setting in the backup is not restored as this cluster has its own setting"+
						" (mode: %v, error policy: %v)", settings.GetPlanStabilityMode(), settings.GetPlanStabilityErrorPolicy())
				}
			}
		}

		// MB-75645: saved plans referencing keyspaces that this restore maps elsewhere or leaves out (the global
		// restore comes after the QUERY_METADATA restore, and is the only one with full keyspace paths)
		if settings.PlanStabilityAvailable() {
			warnSavedPlanKeyspaces(req.FormValue("remap"), req.FormValue("include"), req.FormValue("exclude"))
		}
	default:
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
	return "", nil
}

func doBucketBackup(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	_, bucket := router.RequestValue(req, "bucket")
	af.EventTypeId = audit.API_ADMIN_BACKUP

	switch req.Method {
	case "GET":
		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges(bucket, auth.PRIV_BACKUP_BUCKET), req, af)
		if err != nil {
			return nil, err
		}

		include, err := newFilter(req.FormValue("include"))
		if err != nil {
			return nil, err
		}
		exclude, err := newFilter(req.FormValue("exclude"))
		if err != nil {
			return nil, err
		}
		// this check doesn't force waiting if the migration is active
		version := dictionary.SupportedBackupVersion()
		if version == datastore.BACKUP_NOT_POSSIBLE {
			return nil, errors.NewBackupNotPossible()
		}
		fns := make([]interface{}, 0)
		// do not archive functions if the metadata is already stored in KV
		snapshot := func(name string, v value.Value) error {
			path := algebra.ParsePath(name)
			if len(path) == 4 && path[1] == bucket && filterEval(path, include, exclude, false) {
				fns = append(fns, v)
			}
			return nil
		}
		err1 := functionsStorage.Foreach(bucket, snapshot)
		if err1 != nil {
			if ue, ok := err1.(errors.Error); ok {
				return nil, ue
			}
			return nil, errors.NewServiceErrorBadValue(err1, "UDF backup")
		}

		if version == datastore.BACKUP_VERSION_1 {
			return makeBackupHeaderV1(fns), nil
		}

		seqs, err := sequences.BackupSequences("default", bucket, func(name string) bool {
			path := sequences.ParseName(name)
			return filterEval(path, include, exclude, false)
		})
		if err != nil {
			return nil, err
		}

		keys := make([]string, 1)
		res := make(map[string]value.AnnotatedValue, 1)
		cbo := make([]interface{}, 0)
		err = datastore.ScanSystemCollection(bucket, "cbo::", nil,
			func(key string, systemCollection datastore.Keyspace) errors.Error {
				// Exclude index records as they're bound to the index ID which will differ when restored. Furthermore, indices
				// will be rebuilt following a restore rendering these stats obsolete.
				if strings.Contains(key, "(index)") {
					return nil
				}
				parts := strings.Split(key, "::")
				path, hasUUID, _, err1 := dictionary.GetCBOKeyspaceFromKey(parts[len(parts)-1])
				if err1 != nil {
					logging.Errorf("cbo backup: error from GetCBOKeyspaceFromKey: %v", err1)
					return errors.NewServiceErrorBadValue(err1, fmt.Sprintf("cbo backup: error getting keyspace from document key (%v)",
						parts[len(parts)-1]))
				}
				fullPath := "default:" + bucket + "." + path
				p := algebra.ParsePath(fullPath)
				if len(p) != 4 {
					logging.Errorf("cbo backup: unexpected path %v", fullPath)
					return errors.NewServiceErrorBadValue(nil, fmt.Sprintf("cbo backup: unexpected path %v", fullPath))
				}
				if !hasUUID && !filterEval(p, include, exclude, true) {
					return nil
				}
				keys[0] = key
				errs := systemCollection.Fetch(keys, res, datastore.NULL_QUERY_CONTEXT, nil, nil, false)
				if errs != nil && len(errs) > 0 {
					return errs[0]
				}
				av, ok := res[key]
				if ok {
					if hasUUID {
						// get scope/collection from document
						if scv, ok := av.Field("scope"); ok && scv != nil {
							if sc, ok := scv.Actual().(string); ok {
								p[2] = sc
							} else {
								logging.Errorf("cbo backup: document key %v - scope (%v) not a string (%T)",
									key, scv, scv)
							}
						}
						if cv, ok := av.Field("collection"); ok && cv != nil {
							if c, ok := cv.Actual().(string); ok {
								p[3] = c
							} else {
								logging.Errorf("cbo backup: document key %v - collection (%v) not a string",
									key, cv, cv)
							}
						}
						if !filterEval(p, include, exclude, true) {

							return nil
						}
					}
					b, err := av.MarshalJSON()
					if err == nil {
						d := make(map[string]interface{})
						d["key"] = key
						sn := snappy.Encode(nil, b)
						b64 := base64.StdEncoding.EncodeToString(sn)
						d["value"] = b64
						cbo = append(cbo, d)
					}
				}
				return nil
			}, nil)
		if err != nil {
			return nil, err
		}

		if version == datastore.BACKUP_VERSION_2 {
			return makeBackupHeaderV2(fns, seqs, cbo), nil
		}

		// Backup keyspace level AUS settings
		var ausSettings []interface{}
		if aus.Initialized() {
			var err errors.Error
			ausSettings, err = aus.BackupAusSettings("default", bucket, func(pathParts []string) bool {
				return filterEval(pathParts, include, exclude, true)
			})

			if err != nil {
				return nil, err
			}
		}

		if version == datastore.BACKUP_VERSION_3 {
			return makeBackupHeaderV3(fns, seqs, cbo, nil, nil, ausSettings), nil
		}

		// Backup Plan Stability entries
		var planStability []interface{}
		if settings.PlanStabilityAvailable() && bucket != "" && bucket == dictionary.QUERY_METADATA_BUCKET {
			planStability = make([]interface{}, 0)
			remapCache := plan.NewRemapCache()
			err = datastore.ScanSystemCollection(bucket, "ppn::", nil,
				func(key string, systemCollection datastore.Keyspace) errors.Error {
					keys[0] = key
					errs := systemCollection.Fetch(keys, res, datastore.NULL_QUERY_CONTEXT, nil, nil, false)
					if errs != nil && len(errs) > 0 {
						return errs[0]
					}
					av, ok := res[key]
					if ok {
						val, ok := av.Field("keyspaceReferences")
						if !ok {
							logging.Errorf("Plan Stability Backup: missing keyspaceReferences for key %s", key)
							return nil
						}
						ksrefs, ok := val.Actual().([]interface{})
						if !ok {
							logging.Errorf("Plan Stability Backup: keyspaceReferences for key %s is not an array", key)
							return nil
						}
						// if any of the keyspace referenced does not pass
						// filter evaluation, skip
						for _, ksref := range ksrefs {
							if keyspace, ok := ksref.(string); ok {
								if !filterEval(savedPlanFilterPath(keyspace), include, exclude, true) {
									logging.Infof("Plan Stability Backup: saved plan %s references keyspace %s, "+
										"which does not match the include/exclude filter; skipping it", key, keyspace)
									return nil
								}
							} else {
								logging.Errorf("Plan Stability Backup: keyspace %v is not a string", ksref)
								return nil
							}
						}
						// verify the plan
						val, ok = av.Field("encoded_plan")
						if !ok {
							logging.Errorf("Plan Stability Backup: missing encoded_plan for key %s", key)
							return nil
						}
						encoded_plan, ok := val.Actual().(string)
						if !ok {
							logging.Errorf("Plan Stability Backup: encoded_plan for key %s is not a string", key)
							return nil
						}
						prepared, _, err1 := plan.NewPreparedFromEncodedPlan(encoded_plan, true, remapCache)
						if err1 == nil {
							err1 = prepared.Verify()
							if err1 == nil {
								av.SetField("verified", true)
							} else {
								av.SetField("verification_error", err1.Error())
							}
						} else {
							av.SetField("encoded_plan_error", err1.Error())
						}
						b, err := av.MarshalJSON()
						if err == nil {
							d := make(map[string]interface{})
							d["key"] = key
							sn := snappy.Encode(nil, b)
							b64 := base64.StdEncoding.EncodeToString(sn)
							d["value"] = b64
							planStability = append(planStability, d)
						} else {
							logging.Errorf("Plan Stability Backup: error from MarshalJSON: %v", err)
						}
					}
					return nil
				}, nil)
			if err != nil {
				return nil, err
			}
		}

		// Backup keyspace level Knowledge entries (see natural/knowledge)
		knowledgeEntries, err := knowledge.BackupEntries("default", bucket, func(pathParts []string) bool {
			return filterEval(pathParts, include, exclude, true)
		})
		if err != nil {
			return nil, err
		}

		return makeBackupHeader(fns, seqs, cbo, nil, nil, ausSettings, nil, planStability, knowledgeEntries), nil

	case "POST":
		var iState json.IndexState

		// http.BasicAuth eats the body, so verify credentials after getting the body.
		body, e := ioutil.ReadAll(req.Body)
		defer req.Body.Close()
		if e != nil {
			return nil, errors.NewServiceErrorBadValue(go_errors.New("unable to read body of request"), "restore body")
		}

		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges(bucket, auth.PRIV_BACKUP_BUCKET), req, af)
		if err != nil {
			return nil, err
		}
		fns, seqs, cbo, _, _, ausSettings, _, planStability, knowledgeEntries, e := checkBackupHeader(body)
		if e != nil {
			return nil, errors.NewServiceErrorBadValue(e, "restore body")
		}

		include, err := newFilter(req.FormValue("include"))
		if err != nil {
			return nil, err
		}
		exclude, err := newFilter(req.FormValue("exclude"))
		if err != nil {
			return nil, err
		}
		remap, err := newRemapper(req.FormValue("remap"), "UDF")
		if err != nil {
			return nil, err
		}

		// if it's not an array, we'll try a single function
		if fns[0] != '[' {
			err := doFunctionRestore(fns, 4, bucket, include, exclude, remap)
			if err != nil {
				return nil, err
			}
			return "", nil
		}
		index := 0
		json.SetIndexState(&iState, fns)
		for {
			v, err := iState.FindIndex(index)
			if err != nil {
				iState.Release()
				return nil, errors.NewServiceErrorBadValue(err, "restore body")
			}
			if string(v) == "" {
				break
			}
			index++
			err1 := doFunctionRestore(v, 4, bucket, include, exclude, remap)
			if err1 != nil {
				iState.Release()
				return nil, err1
			}
		}
		iState.Release()

		if seqs != nil {
			remap, err = newRemapper(req.FormValue("remap"), "sequence")
			if err != nil {
				return nil, err
			}
			index = 0
			json.SetIndexState(&iState, seqs)
			for {
				v, err := iState.FindIndex(index)
				if err != nil {
					iState.Release()
					return nil, errors.NewServiceErrorBadValue(err, "restore sequence")
				}
				if string(v) == "" {
					break
				}
				index++
				err1 := doSequenceRestore(v, bucket, include, exclude, remap)
				if err1 != nil {
					iState.Release()
					return nil, err1
				}
			}
			iState.Release()
		}

		if cbo != nil {
			remap, err = newRemapper(req.FormValue("remap"), "cbo")
			if err != nil {
				return nil, err
			}
			store := datastore.GetDatastore()
			if store == nil {
				return nil, errors.NewServiceErrorBadValue(errors.NewNoDatastoreError(), "restore cbo")
			}
			systemCollection, err := store.GetSystemCollection(bucket)
			if err != nil {
				return nil, errors.NewServiceErrorBadValue(err, "restore cbo")
			}

			purge := make(map[string]bool)
			skipped := make(map[string]bool)

			// restore the stats
			index = 0
			json.SetIndexState(&iState, cbo)
			for {
				v, err := iState.FindIndex(index)
				if err != nil {
					iState.Release()
					return nil, errors.NewServiceErrorBadValue(err, "restore cbo")
				}
				if string(v) == "" {
					break
				}
				index++
				err1 := doCBORestore(v, bucket, include, exclude, remap, systemCollection, purge, skipped)
				if err1 != nil {
					iState.Release()
					return nil, err1
				}
			}
			iState.Release()
		}

		// Restore keyspace level AUS settings
		if ausSettings != nil {
			if !aus.Initialized() {
				logging.Errorf("AUS: Cannot restore keyspace level settings as the feature is not supported or not initialized." +
					" The feature is only available on Enterprise Edition clusters migrated to a supported version.")
			} else {
				remap, err = newRemapper(req.FormValue("remap"), "aus setting")

				if err != nil {
					return nil, err
				}
				index = 0
				json.SetIndexState(&iState, ausSettings)
				for {
					v, err := iState.FindIndex(index)
					if err != nil {
						iState.Release()
						return nil, errors.NewServiceErrorBadValue(err, "restore aus setting")
					}

					if string(v) == "" {
						break
					}

					index++

					err1 := doAusSettingsRestore(v, bucket, include, exclude, remap)
					if err1 != nil {
						iState.Release()
						return nil, err1
					}
				}
				iState.Release()
			}
		}

		// Restore Plan Stability entries
		if planStability != nil {
			if !settings.PlanStabilityAvailable() {
				logging.Errorf("Plan Stability: Cannot restore entries as the feature is not supported." +
					" The feature is only available on Enterprise Edition clusters on a supported version.")
			} else {
				remap, err = newRemapper(req.FormValue("remap"), "plan stability")
				if err != nil {
					return nil, err
				}
				store := datastore.GetDatastore()
				if store == nil {
					return nil, errors.NewServiceErrorBadValue(errors.NewNoDatastoreError(), "restore plan stability")
				}
				systemCollection, err := store.GetSystemCollection(bucket)
				if err != nil {
					return nil, errors.NewServiceErrorBadValue(err, "restore plan stability")
				}

				// restore merges: saved plans that are not in the backup are kept, same as CBO statistics and
				// functions; a saved plan in the backup replaces the saved plan with the same name

				// restore plan stability entries
				remapCache := plan.NewRemapCache()
				restoredNames := make([]string, 0, 32)
				index = 0
				json.SetIndexState(&iState, planStability)
				for {
					v, err := iState.FindIndex(index)
					if err != nil {
						evictRestoredPlans(restoredNames)
						iState.Release()
						return nil, errors.NewServiceErrorBadValue(err, "restore plan stability")
					}
					if string(v) == "" {
						break
					}
					index++
					name, err1 := doPlanStabilityRestore(v, bucket, include, exclude, remap, systemCollection, remapCache)
					if err1 != nil {
						// the entries restored so far replace the cached plans as well
						evictRestoredPlans(restoredNames)
						iState.Release()
						return nil, err1
					}
					if name != "" {
						restoredNames = append(restoredNames, name)
					}
				}
				evictRestoredPlans(restoredNames)
				if index > 0 {
					if bucket == "" || bucket != dictionary.QUERY_METADATA_BUCKET {
						logging.Errorf("Plan Stablity Restore: unexpected entries (%d) in bucket %s", index, bucket)
					}
				}
				iState.Release()
			}
		}

		// Restore keyspace level Knowledge entries (see natural/knowledge)
		if knowledgeEntries != nil {
			remap, err = newRemapper(req.FormValue("remap"), "knowledge")
			if err != nil {
				return nil, err
			}
			index = 0
			json.SetIndexState(&iState, knowledgeEntries)
			for {
				v, err := iState.FindIndex(index)
				if err != nil {
					iState.Release()
					return nil, errors.NewServiceErrorBadValue(err, "restore knowledge")
				}
				if string(v) == "" {
					break
				}
				err1 := doKnowledgeRestore(v, index, bucket, include, exclude, remap)
				index++
				if err1 != nil {
					iState.Release()
					return nil, err1
				}
			}
			iState.Release()
		}

		// after restoring cleanup any stale entries in the system collection
		go dictionary.CleanupSystemCollection("default", bucket)

	default:
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
	return "", nil
}

const _MAGIC_KEY = "udfMagic"
const _MAGIC = "4D6172636F2072756C6573"
const _VERSION_KEY = "version"
const _VERSION = "0x04"
const _VERSION_1 = "0x01"
const _VERSION_2 = "0x02"
const _VERSION_3 = "0x03"
const _VERSION_MIN = 1
const _VERSION_MAX = 4
const _UDF_KEY = "udfs"
const _SEQ_KEY = "seqs"
const _CBO_KEY = "cbo"
const _AWR_KEY = "awr"
const _AUS_KEY = "aus"                   // Global AUS settings in system:aus
const _AUS_SETTINGS_KEY = "aus_settings" // Keyspace level AUS settings in system:aus_settings
const _PLAN_STABILITY_KEY = "plan_stability"
const _PLAN_STABILITY_SETTINGS_KEY = "plan_stability_settings"
const _KNOWLEDGE_KEY = "knowledge" // Keyspace level knowledge entries (see natural/knowledge)

func makeBackupHeader(v interface{}, s interface{}, c interface{}, a interface{}, aus interface{},
	ausSettings interface{}, planStabilitySetting interface{}, planStability interface{},
	knowledgeEntries interface{}) interface{} {
	data := make(map[string]interface{}, 4)
	data[_MAGIC_KEY] = _MAGIC
	data[_VERSION_KEY] = _VERSION
	data[_UDF_KEY] = v
	data[_SEQ_KEY] = s
	data[_CBO_KEY] = c
	data[_AWR_KEY] = a
	data[_AUS_KEY] = aus
	data[_AUS_SETTINGS_KEY] = ausSettings
	data[_PLAN_STABILITY_KEY] = planStability
	data[_PLAN_STABILITY_SETTINGS_KEY] = planStabilitySetting
	data[_KNOWLEDGE_KEY] = knowledgeEntries
	return data
}

func makeBackupHeaderV3(v interface{}, s interface{}, c interface{}, a interface{}, aus interface{},
	ausSettings interface{}) interface{} {
	data := make(map[string]interface{}, 4)
	data[_MAGIC_KEY] = _MAGIC
	data[_VERSION_KEY] = _VERSION_3
	data[_UDF_KEY] = v
	data[_SEQ_KEY] = s
	data[_CBO_KEY] = c
	data[_AWR_KEY] = a
	data[_AUS_KEY] = aus
	data[_AUS_SETTINGS_KEY] = ausSettings
	return data
}

func makeBackupHeaderV2(v interface{}, s interface{}, c interface{}) interface{} {
	data := make(map[string]interface{}, 4)
	data[_MAGIC_KEY] = _MAGIC
	data[_VERSION_KEY] = _VERSION_2
	data[_UDF_KEY] = v
	data[_SEQ_KEY] = s
	data[_CBO_KEY] = c
	return data
}

func makeBackupHeaderV1(v interface{}) interface{} {
	data := make(map[string]interface{}, 4)
	data[_MAGIC_KEY] = _MAGIC
	data[_VERSION_KEY] = _VERSION_1
	data[_UDF_KEY] = v
	return data
}

func checkBackupHeader(d []byte) ([]byte, []byte, []byte, []byte, []byte, []byte, []byte, []byte, []byte, errors.Error) {
	var oState json.KeyState
	json.SetKeyState(&oState, d)
	magic, err := oState.FindKey(_MAGIC_KEY)
	if err != nil || string(magic) != "\""+_MAGIC+"\"" {
		oState.Release()
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, errors.NewServiceErrorBadValue(err, "restore: invalid magic")
	}
	version, err := oState.FindKey(_VERSION_KEY)
	var ver uint64
	if err == nil {
		trimmed := strings.Trim(string(version), "\"")
		if !strings.HasPrefix(trimmed, "0x") || len(trimmed) <= 2 {
			return nil, nil, nil, nil, nil, nil, nil, nil, nil, errors.NewServiceErrorBadValue(nil, "restore: invalid version")
		}
		ver, err = strconv.ParseUint(trimmed[2:], 16, 64)
	}
	if err != nil || ver < _VERSION_MIN || ver > _VERSION_MAX {
		oState.Release()
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, errors.NewServiceErrorBadValue(err, "restore: invalid version")
	}
	udfs, err := oState.FindKey(_UDF_KEY)
	if err != nil {
		oState.Release()
		return nil, nil, nil, nil, nil, nil, nil, nil, nil, errors.NewServiceErrorBadValue(err, "restore: missing UDF field")
	}
	// only expect sequences & cbo for version 2+ backup images
	var seqs []byte
	var cbo []byte
	if ver >= 2 {
		seqs, err = oState.FindKey(_SEQ_KEY)
		if err != nil {
			oState.Release()
			return nil, nil, nil, nil, nil, nil, nil, nil, nil, errors.NewServiceErrorBadValue(err, "restore: missing sequences field")
		}
		cbo, err = oState.FindKey(_CBO_KEY)
		if err != nil {
			oState.Release()
			return nil, nil, nil, nil, nil, nil, nil, nil, nil, errors.NewServiceErrorBadValue(err, "restore: missing cbo field")
		}
	}
	var awr []byte
	var aus []byte
	var ausSettings []byte
	if ver >= 3 {
		awr, err = oState.FindKey(_AWR_KEY)
		if err != nil {
			oState.Release()
			return nil, nil, nil, nil, nil, nil, nil, nil, nil, errors.NewServiceErrorBadValue(err, "restore: missing awr field")
		}

		aus, err = oState.FindKey(_AUS_KEY)
		if err != nil {
			oState.Release()
			return nil, nil, nil, nil, nil, nil, nil, nil, nil, errors.NewServiceErrorBadValue(err, "restore: missing aus field")
		}

		ausSettings, err = oState.FindKey(_AUS_SETTINGS_KEY)
		if err != nil {
			oState.Release()
			return nil, nil, nil, nil, nil, nil, nil, nil, nil, errors.NewServiceErrorBadValue(err, "restore: missing aus_settings field")
		}

	}
	var planStabilitySettings []byte
	var planStability []byte
	var knowledgeEntries []byte
	if ver >= 4 {
		planStabilitySettings, err = oState.FindKey(_PLAN_STABILITY_SETTINGS_KEY)
		if err != nil {
			oState.Release()
			return nil, nil, nil, nil, nil, nil, nil, nil, nil, errors.NewServiceErrorBadValue(err, "restore: missing plan_stability_settings field")
		}

		planStability, err = oState.FindKey(_PLAN_STABILITY_KEY)
		if err != nil {
			oState.Release()
			return nil, nil, nil, nil, nil, nil, nil, nil, nil, errors.NewServiceErrorBadValue(err, "restore: missing plan_stability field")
		}

		knowledgeEntries, err = oState.FindKey(_KNOWLEDGE_KEY)
		if err != nil {
			oState.Release()
			return nil, nil, nil, nil, nil, nil, nil, nil, nil, errors.NewServiceErrorBadValue(err, "restore: missing knowledge field")
		}
	}
	oState.Release()
	return udfs, seqs, cbo, awr, aus, ausSettings, planStabilitySettings, planStability, knowledgeEntries, nil
}

type matcher map[string]map[string]bool
type remapper map[string]map[string][]string

func parsePath(p string) []string {
	var out []string

	if strings.IndexByte(p, '\\') < 0 {
		return strings.Split(p, ".")
	}
	wasSlash := false
	elem := ""
	for _, c := range p {
		switch c {
		case '\\':
			wasSlash = true
		case '.':
			if wasSlash {
				elem = elem + string(c)
			} else {
				out = append(out, elem)
				elem = ""
			}
			wasSlash = false
		default:
			elem = elem + string(c)
			wasSlash = false
		}
	}
	if len(elem) > 0 {
		out = append(out, elem)
	}
	return out
}

// filter implements the backup service include and exclude form entries
// only considers scopes and collections
// duplicates entries are not allowed
func newFilter(p string) (matcher, errors.Error) {
	if len(p) == 0 {
		return nil, nil
	}
	paths := strings.Split(p, ",")
	if len(paths) == 0 {
		return nil, nil
	}
	m := make(matcher, len(paths))
	for _, entry := range paths {
		elems := parsePath(entry)
		s, ok := m[elems[0]]

		// found, check and add to scope
		if ok {
			if len(s) > 0 && len(elems) > 1 {
				s[elems[1]] = true
			} else {
				return nil, errors.NewServiceErrorBadValue(go_errors.New("filter includes duplicate entries"),
					"restore parameters")
			}

			// currently we ignore overlapping and duplicates
		} else if len(elems) > 1 {

			// not found, entry has bucket and scope
			m[elems[0]] = map[string]bool{elems[1]: true}
		} else {

			// not found, entry has just scope
			m[elems[0]] = map[string]bool{}
		}
	}
	return m, nil
}

// matchCollections: Whether collection matching should be attempted
func (f matcher) match(p []string, matchCollections bool) bool {
	// Only paths with parts containing a scope can be matched
	if len(p) != 3 && len(p) != 4 {
		return false
	}

	scope, ok := f[p[2]]
	if !ok {
		return false
	}

	// Attempt to only match scope
	if len(scope) == 0 {
		return true
	}

	if !matchCollections {
		// No scope match found. Any collections matches are ignored
		return false
	} else {
		// Check collection matches
		if len(p) == 4 {
			if _, ok := scope[p[3]]; ok {
				return true
			}
		}

		return false
	}

}

func filterEval(path []string, include, exclude matcher, matchCollections bool) bool {
	if len(include) == 0 && len(exclude) == 0 {
		return true
	}
	if len(include) > 0 {
		return include.match(path, matchCollections)
	}
	if len(exclude) > 0 {
		return !exclude.match(path, matchCollections)
	}

	// should never reach this
	return false
}

func newRemapper(p string, serv string) (remapper, errors.Error) {
	if len(p) == 0 {
		return nil, nil
	}
	paths := strings.Split(p, ",")
	if len(paths) == 0 {
		return nil, nil
	}
	m := make(remapper, len(paths))
	for _, entry := range paths {
		rm := strings.Split(entry, ":")
		if len(rm) != 2 {
			return nil, errors.NewServiceErrorBadValue(go_errors.New("remapper is incomplete"), serv+" restore parameter")
		}
		inElems := parsePath(rm[0])
		outElems := parsePath(rm[1])
		if len(inElems) != len(outElems) || len(inElems) > 2 {
			return nil, errors.NewServiceErrorBadValue(go_errors.New("remapper has mismatching or invalid entries"),
				serv+" restore parameter")
		}
		s, ok := m[inElems[0]]

		// found, check and add to bucket
		if ok {
			_, foundEmpty := s[""]
			if len(inElems) > 0 && !foundEmpty {
				s[inElems[1]] = outElems
			} else {
				return nil, errors.NewServiceErrorBadValue(go_errors.New("filter includes duplicate entries"),
					serv+" restore parameter")
			}

			// currently we ignore overlapping and duplicates
		} else if len(inElems) > 1 {

			// not found, entry has scope and collection
			m[inElems[0]] = map[string][]string{inElems[1]: outElems}
		} else {

			// not found, entry has just scope
			m[inElems[0]] = map[string][]string{"": outElems}
		}
	}
	return m, nil
}

// Remapping of scopes and collections
// remapCollections: Whether collection remapping should be attempted
func (r remapper) remap(bucket string, path []string, remapCollections bool) {

	// Only paths with scope can be remapped
	if bucket == "" || (len(path) != 3 && len(path) != 4) {
		return
	}

	path[1] = bucket
	scope, ok := r[path[2]]

	if ok {
		if remapCollections {
			// Attempt collection remap
			if len(path) == 4 {

				// Get the collection's remap
				remap, okC := scope[path[3]]
				if okC {
					// Collection's remap should contain the name of the scope and collection to be remapped to
					if len(remap) == 2 {
						path[2] = remap[0]
						path[3] = remap[1]
						return
					}
				}
			}
		}

		// Attempt to perform scope remap, if remapCollections=false or collection has no remap specified
		// in order to remap functions, sequences we must be remapping scopes, not individual collections

		// Get the scope's remap
		target, ok := scope[""]
		if ok {
			path[2] = target[0]
		}
	}
}

// Restore semantics:
//   - for global functions, no include, exclude remap is possible.
//     any non global functions passed will simply be skipped
//   - for scope functions, include, exclude and remap will only operate at scope level
//     currently no check is made that the target scope exist, which may very well leave stale function definitions
//   - for both cases the only thing that counts is the name, and not the signature, it is therefore possible to go back in
//     time and restore function definitions with different parameter lists
//   - remapping to an existing scope will replace existing functions, with the same or different signature, which may not be
//     intended, however a different conflict resolution would prevent going back in time
//   - be aware that remapping may have other side effects: for query context based statements contained within functions, the new
//     targets will be under the new bucket / scope query context, while accesses with full path will remain unchanged.
//     this makes perfect sense, but may not necessarely be what the user intended
func doFunctionRestore(v []byte, l int, b string, include, exclude matcher, remap remapper) errors.Error {
	var oState json.KeyState

	json.SetKeyState(&oState, v)
	identity, err := oState.FindKey("identity")
	if err != nil {
		oState.Release()
		return errors.NewServiceErrorBadValue(err, "UDF missing identity")
	}
	definition, err := oState.FindKey("definition")
	if err != nil {
		oState.Release()
		return errors.NewServiceErrorBadValue(err, "UDF missing body")
	}
	oState.Release()
	if string(identity) == "" || string(definition) == "" {
		return errors.NewServiceErrorBadValue(go_errors.New("missing function definition or body"), "UDF restore")
	}
	path, err1 := functionsResolver.MakePath(identity)
	if err1 != nil {
		return errors.NewServiceErrorBadValue(err1, "UDF restore")
	}

	// we skip the entries that do no apply
	if len(path) != l {
		return nil
	}

	if l == 2 || filterEval(path, include, exclude, false) {
		source := algebra.NewPathFromElements(path).QueryContext()
		remap.remap(b, path, false)

		name, err1 := functionsBridge.NewFunctionName(path, path[0], "")
		if err1 != nil {
			return errors.NewServiceErrorBadValue(err1, "UDF restore")
		}
		// a function moved to another scope uses the objects of its new scope, unless its text has their full path
		body, err1 := functionsResolver.MakeBodyForScope(name.Name(), definition, path[0], source, name.QueryContext())
		if err1 != nil {
			return errors.NewServiceErrorBadValue(err1, "UDF restore")
		}
		return name.Save(body, true)
	}
	return nil
}

func doTransaction(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	_, txId := router.RequestValue(req, "txid")

	af.EventTypeId = audit.API_ADMIN_TRANSACTIONS
	af.Name = txId

	if req.Method == "DELETE" {
		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:transactions", auth.PRIV_SYSTEM_WRITE), req, af)
		if err != nil {
			return nil, err
		}
		return true, transactions.DeleteTransContext(txId, true)
	} else if req.Method == "GET" || req.Method == "POST" {
		err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:transactions", auth.PRIV_SYSTEM_READ),
			req, af)
		if err != nil {
			return nil, err
		}
		if isInternal {
			// Do not audit internal requests. They are an internal API used
			// only for queries to system:transactions, and would cause too
			// many log messages to be generated.
			af.EventTypeId = audit.API_DO_NOT_AUDIT
		} else {

			// the staged mutations are document data from any keyspace: admins only
			err, _ = endpoint.verifyCredentialsFromRequest(getPrivileges("", auth.PRIV_ADMIN), req, af)
			if err != nil {
				return nil, err
			}
		}

		var res interface{}
		transactions.TransactionEntryDo(txId, func(d interface{}) {
			entry := d.(*transactions.TranContext)
			itemMap := map[string]interface{}{}

			// system:transactions fetches remote entries here: it does not show the mutations
			entry.Content(itemMap, !isInternal)
			res = itemMap
		})
		return res, nil
	} else {
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func doTransactions(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request,
	af *audit.ApiAuditFields) (interface{}, errors.Error) {
	af.EventTypeId = audit.API_ADMIN_TRANSACTIONS
	switch req.Method {
	case "GET":
		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:transactions", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}

		numTransactions := transactions.CountTransContext()
		data := make([]map[string]interface{}, 0, numTransactions)

		snapshot := func(name string, d interface{}) bool {
			tranContext := d.(*transactions.TranContext)
			entry := map[string]interface{}{}
			tranContext.Content(entry, false)
			data = append(data, entry)
			return true
		}

		transactions.TransactionEntriesForeach(snapshot, nil)
		return data, nil
	default:
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func doActiveRequest(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	_, requestId := router.RequestValue(req, "request")

	af.EventTypeId = audit.API_ADMIN_ACTIVE_REQUESTS
	af.Request = requestId

	if req.Method == "GET" || req.Method == "POST" {
		userName, isInternal, err := endpoint.activeRequestsUser(req, af)
		if err != nil {
			return nil, err
		}
		if isInternal {
			// Do not audit internal requests. They are an internal API used
			// only for queries to system:active_requests, and would cause too
			// many log messages to be generated.
			af.EventTypeId = audit.API_DO_NOT_AUDIT
		}
		durStyle, _ := util.IsDurationStyle(req.FormValue("duration_style"))
		return processActiveRequest(endpoint, requestId, userName, (req.Method == "POST"), doRedact(req), durStyle), nil

	} else if req.Method == "DELETE" {
		userName, isInternal, err := endpoint.activeRequestsUser(req, af)
		if err != nil {
			return nil, err
		}

		// a cancel another node sends on behalf of a user is audited as that user, not the internal user
		if isInternal && userName != "" {
			af.Users = []string{userName}
		}

		// other users' requests are treated as non existent
		if !endpoint.actives.Delete(requestId, true, func(r server.Request) bool {
			return server.IsRequestOwner(r, userName)
		}) {
			return nil, errors.NewSystemStmtNotFoundError(nil, requestId)
		}

		// a cancel from another node is audited by the node that ran the DELETE on system:active_requests
		if !isInternal {
			auditRequestCancel(&audit.RequestCancelFields{
				Users:         af.Users,
				RemoteAddress: af.RemoteAddress,
				UserAgent:     req.UserAgent(),
				Cancelled: []audit.CancelledRequest{{RequestId: requestId,
					Node: distributed.RemoteAccess().WhoAmI()}},
			})
		}
		return true, nil
	} else {
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

// audits the requests cancelled by a DELETE on /admin/active_requests; a variable, for tests
var auditRequestCancel = audit.SubmitRequestCancel

func processActiveRequest(endpoint *HttpEndpoint, requestId string, userName string, profiling bool, redact bool,
	durStyle util.DurationStyle) interface{} {

	var res interface{}

	_ = endpoint.actives.Get(requestId, func(request server.Request) {
		if !server.IsRequestOwner(request, userName) {
			return
		}
		res = activeRequestWorkHorse(endpoint, request, profiling, redact, durStyle)
	})
	return res
}

func activeRequestWorkHorse(endpoint *HttpEndpoint, request server.Request, profiling bool, redact bool,
	durStyle util.DurationStyle) interface{} {

	prof := false
	ctrl := false
	if profiling {
		p := request.Profile()
		if p == server.ProfUnset {
			p = endpoint.server.Profile()
		}
		prof = (p == server.ProfOn || p == server.ProfBench) && !request.Sensitive()

		ctr := request.Controls()
		if ctr == value.NONE {
			ctrl = endpoint.server.Controls()
		} else {
			ctrl = (ctr == value.TRUE)
		}
	}
	return request.Format(durStyle, ctrl, prof, redact)
}

func doActiveRequests(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_ACTIVE_REQUESTS
	userName, _, err := endpoint.activeRequestsUser(req, af)
	if err != nil {
		return nil, err
	}

	numRequests, err := endpoint.actives.Count()
	if err != nil {
		return nil, err
	}

	requests := make([]interface{}, 0, numRequests)
	profiling := req.Method == "POST"
	durStyle, _ := util.IsDurationStyle(req.FormValue("duration_style"))

	redact := doRedact(req)
	endpoint.actives.ForEach(func(requestId string, request server.Request) bool {
		if server.IsRequestOwner(request, userName) {
			r := activeRequestWorkHorse(endpoint, request, profiling, redact, durStyle)
			requests = append(requests, r)
		}
		return true
	}, nil)
	return requests, nil
}

func CaptureActiveRequests(endpoint *HttpEndpoint, w io.Writer) error {
	var buf bytes.Buffer
	var err error
	first := true
	_, err = w.Write([]byte{'['})
	if err != nil {
		return err
	}
	endpoint.actives.ForEach(func(requestId string, request server.Request) bool {
		if !first {
			_, err = w.Write([]byte{','})
		}
		if err == nil {
			sensitive := request.Sensitive()
			r := activeRequestWorkHorse(endpoint, request, true, true, util.GetDurationStyle())
			// Remove statement fields for sensitive statements
			if sensitive {
				if m, ok := r.(map[string]interface{}); ok {
					delete(m, "statement")
					delete(m, "sanitized_statement")
					delete(m, "preparedText")
				}
			}
			err = json.MarshalNoEscapeToBuffer(r, &buf)
			if err == nil {
				_, err = buf.WriteTo(w)
				buf.Reset()
			}
		}
		first = false
		return err == nil
	}, nil)
	if err == nil {
		_, err = w.Write([]byte{']', '\n'})
	}
	return err
}

func doCompletedRequest(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	_, requestId := router.RequestValue(req, "request")

	af.EventTypeId = audit.API_ADMIN_COMPLETED_REQUESTS
	af.Request = requestId

	if req.Method == "GET" || req.Method == "POST" {
		err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:completed_requests", auth.PRIV_SYSTEM_READ),
			req, af)
		if err != nil {
			return nil, err
		}
		if isInternal {
			// Do not audit internal requests. They are an internal API used
			// only for queries to system:completed_requests, and would cause too
			// many log messages to be generated.
			af.EventTypeId = audit.API_DO_NOT_AUDIT
		}
		impersonate, err1 := endpoint.getImpersonate(req)
		if err1 != nil {
			return nil, err1
		}
		durStyle, _ := util.IsDurationStyle(req.FormValue("duration_style"))
		return processCompletedRequest(requestId, impersonate, (req.Method == "POST"), doRedact(req), durStyle), nil
	} else if req.Method == "DELETE" {
		err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:completed_requests", auth.PRIV_SYSTEM_READ),
			req, af)
		if err != nil {
			return nil, err
		}
		impersonate, err1 := endpoint.getImpersonate(req)
		if err1 != nil {
			return nil, err1
		}
		err = server.RequestDelete(requestId, func(request *server.RequestLogEntry) bool {
			return impersonate == "" || impersonate == request.Users
		})
		if err != nil {
			return nil, err
		} else {
			return true, nil
		}
	} else {
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func processCompletedRequest(requestId string, userName string, profiling bool, redact bool,
	durStyle util.DurationStyle) interface{} {

	var res interface{}

	server.RequestDo(requestId, func(request *server.RequestLogEntry) {
		if userName != "" && userName != request.Users {
			return
		}
		res = request.Format(profiling, redact, durStyle)
	})
	return res
}

func doCompletedRequests(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_COMPLETED_REQUESTS
	err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:completed_requests", auth.PRIV_SYSTEM_READ), req, af)
	if err != nil {
		return nil, err
	}

	numRequests := server.RequestsCount()
	requests := make([]interface{}, 0, numRequests)
	profiling := req.Method == "POST"

	durStyle, _ := util.IsDurationStyle(req.FormValue("duration_style"))
	redact := doRedact(req)
	server.RequestsForeach(func(requestId string, request *server.RequestLogEntry) bool {
		r := request.Format(profiling, redact, durStyle)
		requests = append(requests, r)
		return true
	}, nil)
	return requests, nil
}

func CaptureCompletedRequests(w io.Writer) error {
	var buf bytes.Buffer
	var err error
	first := true
	_, err = w.Write([]byte{'['})
	if err != nil {
		return err
	}
	server.RequestsForeach(func(requestId string, request *server.RequestLogEntry) bool {
		if !first {
			_, err = w.Write([]byte{','})
		}
		if err == nil {
			r := request.Format(true, true, util.GetDurationStyle())
			err = json.MarshalNoEscapeToBuffer(r, &buf)
			if err == nil {
				_, err = buf.WriteTo(w)
				buf.Reset()
			}
		}
		first = false
		return err == nil
	}, nil)
	if err == nil {
		_, err = w.Write([]byte{']', '\n'})
	}
	return err
}

func doPreparedIndex(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_INDEXES_PREPAREDS
	err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:prepareds", auth.PRIV_SYSTEM_READ), req, af)
	if err != nil {
		return nil, err
	}
	if isInternal {
		// sent by another query node for a query on the system keyspace
		af.EventTypeId = audit.API_DO_NOT_AUDIT
	}
	userName, tenantName, err := endpoint.getImpersonateBucket(req)
	if err != nil {
		return nil, err
	}
	numEntries := prepareds.CountPrepareds()
	keys := make([]string, 0, numEntries)
	var snapshot func(key string, request *prepareds.CacheEntry) bool

	if userName == "" {
		snapshot = func(key string, prepared *prepareds.CacheEntry) bool {
			keys = append(keys, key)
			return true
		}
	} else {
		snapshot = func(key string, prepared *prepareds.CacheEntry) bool {
			if prepared.Prepared.Tenant() == tenantName {
				keys = append(keys, key)
			}
			return true
		}
	}
	prepareds.PreparedsForeach(snapshot, nil)
	return keys, nil
}

func doRequestIndex(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_INDEXES_ACTIVE_REQUESTS
	userName, isInternal, err := endpoint.activeRequestsUser(req, af)
	if isInternal {
		// sent by another query node for a query on the system keyspace
		af.EventTypeId = audit.API_DO_NOT_AUDIT
	}
	if err != nil {
		return nil, err
	}
	numEntries, err := endpoint.actives.Count()
	if err != nil {
		return nil, err
	}
	requests := make([]string, 0, numEntries)
	endpoint.actives.ForEach(func(requestId string, request server.Request) bool {
		if server.IsRequestOwner(request, userName) {
			requests = append(requests, requestId)
		}
		return true
	}, nil)
	return requests, nil
}

func doCompletedIndex(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_INDEXES_COMPLETED_REQUESTS
	err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:completed_requests", auth.PRIV_SYSTEM_READ), req, af)
	if err != nil {
		return nil, err
	}
	if isInternal {
		// sent by another query node for a query on the system keyspace
		af.EventTypeId = audit.API_DO_NOT_AUDIT
	}
	userName, err := endpoint.getImpersonate(req)
	if err != nil {
		return nil, err
	}
	numEntries := server.RequestsCount()
	completed := make([]string, 0, numEntries)
	var snapshot func(requestId string, request *server.RequestLogEntry) bool

	if userName == "" {
		snapshot = func(requestId string, request *server.RequestLogEntry) bool {
			completed = append(completed, requestId)
			return true
		}
	} else {
		snapshot = func(requestId string, request *server.RequestLogEntry) bool {

			// ditto
			if userName == request.Users {
				completed = append(completed, requestId)
			}
			return true
		}
	}
	server.RequestsForeach(snapshot, nil)
	return completed, nil
}

func doFunctionsIndex(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_INDEXES_FUNCTIONS
	err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:functions_cache", auth.PRIV_SYSTEM_READ), req, af)
	if err != nil {
		return nil, err
	}
	if isInternal {
		// sent by another query node for a query on the system keyspace
		af.EventTypeId = audit.API_DO_NOT_AUDIT
	}
	return functions.NameFunctions(), nil
}

func doDictionaryIndex(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_INDEXES_DICTIONARY
	err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:dictionary_cache", auth.PRIV_SYSTEM_READ), req, af)
	if err != nil {
		return nil, err
	}
	if isInternal {
		// sent by another query node for a query on the system keyspace
		af.EventTypeId = audit.API_DO_NOT_AUDIT
	}
	return dictionary.NameDictCacheEntries(), nil
}

func doTasksIndex(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_INDEXES_TASKS
	err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:tasks", auth.PRIV_SYSTEM_READ), req, af)
	if err != nil {
		return nil, err
	}
	if isInternal {
		// sent by another query node for a query on the system keyspace
		af.EventTypeId = audit.API_DO_NOT_AUDIT
	}
	return scheduler.NameTasks(), nil
}

func doTransactionsIndex(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request,
	af *audit.ApiAuditFields) (interface{}, errors.Error) {
	af.EventTypeId = audit.API_ADMIN_INDEXES_TRANSACTIONS
	err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:transactions", auth.PRIV_SYSTEM_READ), req, af)
	if err != nil {
		return nil, err
	}
	if isInternal {
		// sent by another query node for a query on the system keyspace
		af.EventTypeId = audit.API_DO_NOT_AUDIT
	}
	return transactions.NameTransactions(), nil
}

var localData = map[string]string{
	"load":             "gauge",
	"load_factor":      "gauge",
	"active_requests":  "gauge",
	"queued_requests":  "gauge",
	"allocated_values": "counter",
	"node_memory":      "gauge",
	"node_rss":         "gauge",
	"temp_hwm":         "counter",
	"temp_usage":       "gauge",
}

func isLocal(metric string) bool {
	return localData[metric] != ""
}

func getLocalData(serv *server.Server, metric string) map[string]interface{} {
	values := make(map[string]interface{})
	switch metric {
	case "load":
		values["value"] = serv.Load()
	case "load_factor":
		values["value"] = serv.LoadFactor()
	case "active_requests":
		values["count"] = serv.ActiveRequests()
	case "queued_requests":
		values["count"] = serv.QueuedRequests()
	case "allocated_values":
		values["value"] = value.AllocatedValuesCount()
	case "node_memory":
		values["value"] = memory.AllocatedMemory()
	case "node_rss":
		if stats, err := system.NewSystemStats(); err == nil {
			if _, rss, err := stats.ProcessRSS(); err == nil {
				values["value"] = rss
			} else {
				values["value"] = 0
			}
			stats.Close()
		}
	case "temp_hwm":
		_, values["value"] = util.TempStats()
	case "temp_usage":
		values["value"], _ = util.TempStats()
	}
	return values
}

func localValue(serv *server.Server, metric string) interface{} {
	switch metric {
	case "load":
		return serv.Load()
	case "load_factor":
		return serv.LoadFactor()
	case "active_requests":
		return serv.ActiveRequests()
	case "queued_requests":
		return serv.QueuedRequests()
	case "allocated_values":
		return value.AllocatedValuesCount()
	case "node_memory":
		return memory.AllocatedMemory()
	case "node_rss":
		var rss uint64
		if stats, err := system.NewSystemStats(); err == nil {
			if _, rss, err = stats.ProcessRSS(); err != nil {
				rss = 0
			}
			stats.Close()
		}
		return rss
	case "temp_hwm":
		_, t := util.TempStats()
		return t
	case "temp_usage":
		t, _ := util.TempStats()
		return t
	}
	return nil
}

func getMetricData(metric accounting.Metric, stats bool) map[string]interface{} {
	values := make(map[string]interface{})
	switch metric := metric.(type) {
	case accounting.Counter:
		values["count"] = metric.Count()
	case accounting.Gauge:
		values["value"] = metric.Value()
	case accounting.Meter:
		values["count"] = metric.Count()
		if stats {
			values["1m.rate"] = metric.Rate1()
			values["5m.rate"] = metric.Rate5()
			values["15m.rate"] = metric.Rate15()
			values["mean.rate"] = metric.RateMean()
		} else {
			values["1m_rate"] = metric.Rate1()
			values["5m_rate"] = metric.Rate5()
			values["15m_rate"] = metric.Rate15()
			values["mean_rate"] = metric.RateMean()
		}

	case accounting.Timer:
		ps := metric.Percentiles([]float64{0.5, 0.75, 0.95, 0.99, 0.999})
		values["count"] = metric.Count()
		values["min"] = metric.Min()
		values["max"] = metric.Max()
		values["mean"] = metric.Mean()
		values["stddev"] = metric.StdDev()
		values["median"] = ps[0]
		if stats {
			values["75%"] = ps[1]
			values["95%"] = ps[2]
			values["99%"] = ps[3]
			values["99.9%"] = ps[4]
			values["1m.rate"] = metric.Rate1()
			values["5m.rate"] = metric.Rate5()
			values["15m.rate"] = metric.Rate15()
			values["mean.rate"] = metric.RateMean()
		} else {
			values["p75"] = ps[1]
			values["p95"] = ps[2]
			values["p99"] = ps[3]
			values["p99point9"] = ps[4]
			values["1m_rate"] = metric.Rate1()
			values["5m_rate"] = metric.Rate5()
			values["15m_rate"] = metric.Rate15()
			values["mean_rate"] = metric.RateMean()
		}
	case accounting.Histogram:
		ps := metric.Percentiles([]float64{0.5, 0.75, 0.95, 0.99, 0.999})
		values["count"] = metric.Count()
		values["min"] = metric.Min()
		values["max"] = metric.Max()
		values["mean"] = metric.Mean()
		values["stddev"] = metric.StdDev()
		values["median"] = ps[0]
		if stats {
			values["75%"] = ps[1]
			values["95%"] = ps[2]
			values["99%"] = ps[3]
			values["99.9%"] = ps[4]
		} else {
			values["p75"] = ps[1]
			values["p95"] = ps[2]
			values["p99"] = ps[3]
			values["p99point9"] = ps[4]
		}
	}
	return values
}

func doForceGC(ep *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_GC
	err, _ := ep.verifyCredentialsFromRequest(getPrivileges("", auth.PRIV_CLUSTER_ADMIN), req, af)
	if err != nil {
		return nil, err
	}

	var before runtime.MemStats
	var after runtime.MemStats
	resp := make(map[string]interface{}, 3)
	switch req.Method {
	case "GET":
		runtime.ReadMemStats(&before)
		runtime.GC()
		runtime.ReadMemStats(&after)
		var freed uint64
		if before.HeapAlloc >= after.HeapAlloc {
			freed = before.HeapAlloc - after.HeapAlloc
		}
		logging.Warnf("Admin endpoint forced GC. Freed: %v", ffdc.Human(freed))
		resp["status"] = "GC invoked"
		resp["freed"] = freed
	case "POST":
		var before runtime.MemStats
		var after runtime.MemStats
		runtime.ReadMemStats(&before)
		debug.FreeOSMemory()
		runtime.ReadMemStats(&after)

		var freed uint64
		if before.HeapAlloc >= after.HeapAlloc {
			freed = before.HeapAlloc - after.HeapAlloc
		}

		var released uint64
		if after.HeapReleased >= before.HeapReleased {
			released = after.HeapReleased - before.HeapReleased
		}

		logging.Warnf("Admin endpoint forced GC. Freed: %v Released: %v",
			ffdc.Human(freed),
			ffdc.Human(released))
		resp["status"] = "GC invoked and memory released"
		resp["freed"] = freed
		resp["released"] = released
	}
	return resp, nil
}

var earliest time.Time

func doManualFFDC(ep *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_FFDC
	err, _ := ep.verifyCredentialsFromRequest(getPrivileges("", auth.PRIV_CLUSTER_ADMIN), req, af)
	if err != nil {
		return nil, err
	}

	logging.Warnf("Manual FFDC collection invoked.")
	if ffdc.Capture(ffdc.Manual) {
		ffdc.Reset(ffdc.Manual)
		resp := make(map[string]interface{}, 2)
		resp["status"] = "FFDC invoked."
		earliest = time.Now().Add(ffdc.FFDC_MIN_INTERVAL)
		resp["next_earliest"] = earliest.Format(util.DEFAULT_FORMAT)
		return resp, nil
	} else {
		if time.Now().Before(earliest) {
			return nil, errors.NewAdminManualFFDCError("Ensure sufficient interval between invocations.",
				int(earliest.Sub(time.Now()).Seconds()))
		} else {
			return nil, errors.NewAdminManualFFDCError("", 0)
		}
	}
}

// only query's own log files (query.log, its rotations and FFDC dumps) may be served
func isQueryLogFile(name string) bool {
	return name == "query.log" || strings.HasPrefix(name, "query.log.") || strings.HasPrefix(name, ffdc.FileNamePrefix+"_")
}

// queryLogFilePath returns the path of the requested query log file, which must be directly in the log directory,
// or the HTTP status and error for the request
func queryLogFilePath(logDir string, fileParam string) (string, int, error) {
	if fileParam == "" {
		fileParam = "query.log"
	}
	fileName := filepath.Clean(filepath.Join(logDir, fileParam))
	if logDir != filepath.Dir(fileName) {
		return "", http.StatusBadRequest, fmt.Errorf("Attempt to access a file outside of Couchbase log directory")
	}
	if !isQueryLogFile(filepath.Base(fileName)) {
		return "", http.StatusForbidden, fmt.Errorf("Attempt to access a non-query log file")
	}
	return fileName, http.StatusOK, nil
}

// logError sets the HTTP status of a /admin/log request that fails before any of the log has been written
// (writeError does not set it for log errors, as once streaming has started the header has already been sent)
func logError(w http.ResponseWriter, af *audit.ApiAuditFields, status int, e error) errors.Error {
	setLogErrorStatus(w, af, status)
	return errors.NewAdminLogError(e)
}

func setLogErrorStatus(w http.ResponseWriter, af *audit.ApiAuditFields, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	af.HttpResultCode = status
}

// logResumePos returns where to resume sending a log that has been reopened at pos: from the start if it is not the
// file sent so far (it has been rotated), it has shrunk (it has been truncated) or it cannot be checked
func logResumePos(prev os.FileInfo, cur os.FileInfo, pos int64) int64 {
	if cur == nil || cur.Size() < pos || (prev != nil && !os.SameFile(prev, cur)) {
		return 0
	}
	return pos
}

// openLogReader returns a reader for the log in file, decrypting it if it is encrypted, positioned at pos in the file
// (0 is the start of the log); getKey is nil when there is no encryption manager
func openLogReader(file *os.File, pos int64, getKey func(keyId string) (*encryption.EaRKey, errors.Error)) (
	io.ReadSeekCloser, errors.Error) {

	if !encryption.IsCBEFReader(file) {

		// IsCBEFReader has read the start of the file
		if _, e := file.Seek(pos, io.SeekStart); e != nil {
			return nil, errors.NewAdminLogError(e)
		}
		return file, nil
	}
	if getKey == nil {
		return nil, errors.NewEncryptionError(errors.E_NO_ENCRYPTION_MANAGER, nil)
	}
	if _, e := file.Seek(0, io.SeekStart); e != nil {
		return nil, errors.NewAdminLogError(e)
	}
	cursor, e := encryption.NewCBEFCursor(file, getKey)
	if e != nil {
		return nil, errors.NewAdminLogError(e)
	}

	// a new cursor is already past the header, where the log starts
	if pos > 0 {
		if _, e := cursor.Seek(pos, io.SeekStart); e != nil {
			return nil, errors.NewAdminLogError(e)
		}
	}
	return cursor, nil
}

// the HTTP status for a failure to open a log file
func logOpenStatus(e error) int {
	switch {
	case os.IsNotExist(e):
		return http.StatusNotFound
	case os.IsPermission(e):
		return http.StatusForbidden
	default:
		return http.StatusInternalServerError
	}
}

func doLog(ep *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_STREAM_LOG
	err, _ := ep.verifyCredentialsFromRequest(getPrivileges("", auth.PRIV_LOGS_READ), req, af)
	if err != nil {
		return nil, err
	}

	// The fileParam is already URL decoded
	_, fileParam := router.RequestValue(req, "file")
	stream := strings.Contains(req.URL.Path, "/stream/")

	// audit the file as requested, so that rejected requests record it too
	adt := make(map[string]interface{}, 2)
	adt["file"] = fileParam
	adt["stream"] = stream
	af.Values = adt

	var file *os.File
	var reader io.ReadSeekCloser
	var info os.FileInfo
	var e error
	var n int64

	// a plain log's reader is the file itself; an encrypted log's reader does not close the file
	closeLog := func() {
		if reader != nil && reader != file {
			reader.Close()
		}
		if file != nil {
			file.Close()
		}
		reader = nil
		file = nil
	}
	defer closeLog()

	logDir := ffdc.GetPath()
	if logDir == "" {
		return nil, logError(w, af, http.StatusInternalServerError, fmt.Errorf("Couchbase log directory not set"))
	}

	fileName, status, e := queryLogFilePath(logDir, fileParam)
	if e != nil {
		return nil, logError(w, af, status, e)
	}
	adt["file"] = fileName

	if file, e = os.Open(fileName); e != nil {
		return nil, logError(w, af, logOpenStatus(e), e)
	}
	info, _ = file.Stat()

	var getKey func(keyId string) (*encryption.EaRKey, errors.Error)
	if encMgr := ep.server.EncryptionManager(); encMgr != nil {
		getKey = func(keyId string) (*encryption.EaRKey, errors.Error) {
			return encMgr.GetKey(encryption.KeyDataType{TypeName: encryption.LOG_KEY_DATATYPE}, keyId)
		}
	}

	if reader, err = openLogReader(file, 0, getKey); err != nil {

		// writeError sets the status only for errors other than log errors
		if err.Code() == errors.E_ADMIN_LOG {
			setLogErrorStatus(w, af, http.StatusInternalServerError)
		}
		return nil, err
	}

	for {

		n, e = io.Copy(w, reader)
		if e != nil && e != io.EOF {

			// any part of the log already sent went with an implicit 200, which the error cannot change
			af.HttpResultCode = http.StatusOK
			return nil, errors.NewAdminLogError(e)
		}
		if !stream {
			return textPlain(""), nil
		}
		if n == 0 && req.Context().Err() != nil {
			return textPlain(""), nil
		}

		pos, _ := file.Seek(0, io.SeekCurrent)
		closeLog()

		time.Sleep(time.Second)
		if file, e = os.Open(fileName); e != nil {
			af.HttpResultCode = http.StatusOK
			return nil, errors.NewAdminLogError(e)
		}
		prev := info
		info, _ = file.Stat()
		pos = logResumePos(prev, info, pos)
		if reader, err = openLogReader(file, pos, getKey); err != nil {
			af.HttpResultCode = http.StatusOK
			return nil, err
		}
	}
}

func doSequenceIndex(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_SEQUENCES
	err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:sequences", auth.PRIV_SYSTEM_READ), req, af)
	if err != nil {
		return nil, err
	}
	if isInternal {
		// sent by another query node for a query on the system keyspace
		af.EventTypeId = audit.API_DO_NOT_AUDIT
	}
	return sequences.ListCachedSequences(), nil
}

func doSequence(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	_, name := router.RequestValue(req, "name")
	af.EventTypeId = audit.API_ADMIN_SEQUENCES
	af.Name = name

	if req.Method == "GET" {
		err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:sequences", auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}
		if isInternal {
			// sent by another query node for a query on the system keyspace
			af.EventTypeId = audit.API_DO_NOT_AUDIT
		}
		var res interface{}
		av, err := sequences.FetchSequence(name, true)
		if av != nil {
			res = av.Actual()
		}
		return res, nil
	} else {
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func doMigration(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_MIGRATION
	err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("", auth.PRIV_ADMIN), req, af)
	if err != nil {
		return nil, err
	}

	if req.Method == "DELETE" {
		res, err := datastore.AbortMigration()
		if err != nil {
			return textPlain(err.Error()), err
		}
		return textPlain(res), nil
	}
	return nil, errors.NewServiceErrorHttpMethod(req.Method)
}

func doSequenceRestore(v []byte, b string, include, exclude matcher, remap remapper) errors.Error {
	var oState json.KeyState
	json.SetKeyState(&oState, v)
	bidentity, err := oState.FindKey("identity")
	if err != nil {
		oState.Release()
		return errors.NewServiceErrorBadValue(err, "sequence restore: missing identity")
	}
	bstart, err := oState.FindKey("start")
	if err != nil {
		oState.Release()
		return errors.NewServiceErrorBadValue(err, "sequence restore: missing start")
	}
	binitial, err := oState.FindKey("initial")
	if err != nil {
		oState.Release()
		return errors.NewServiceErrorBadValue(err, "sequence restore: missing initial")
	}
	bcache, err := oState.FindKey("cache")
	if err != nil {
		oState.Release()
		return errors.NewServiceErrorBadValue(err, "sequence restore: missing cache")
	}
	bcycle, err := oState.FindKey("cycle")
	if err != nil {
		oState.Release()
		return errors.NewServiceErrorBadValue(err, "sequence restore: missing cycle")
	}
	bincrement, err := oState.FindKey("increment")
	if err != nil {
		oState.Release()
		return errors.NewServiceErrorBadValue(err, "sequence restore: missing increment")
	}
	bmax, err := oState.FindKey("max")
	if err != nil {
		oState.Release()
		return errors.NewServiceErrorBadValue(err, "sequence restore: missing max")
	}
	bmin, err := oState.FindKey("min")
	if err != nil {
		oState.Release()
		return errors.NewServiceErrorBadValue(err, "sequence restore: missing min")
	}
	oState.Release()
	name := strings.Trim(string(bidentity), "\"")
	if name == "" {
		return errors.NewServiceErrorBadValue(err, "sequence restore: name invalid")
	}
	path := sequences.ParseName(name)
	start, err := strconv.ParseInt(strings.Trim(string(bstart), "\""), 10, 64)
	if err != nil {
		return errors.NewServiceErrorBadValue(err, "sequence restore: start invalid")
	}
	initial, err := strconv.ParseInt(strings.Trim(string(binitial), "\""), 10, 64)
	if err != nil {
		return errors.NewServiceErrorBadValue(err, "sequence restore: initial invalid")
	}
	cache, err := strconv.ParseUint(strings.Trim(string(bcache), "\""), 10, 64)
	if err != nil {
		return errors.NewServiceErrorBadValue(err, "sequence restore: cache invalid")
	}
	cycle, err := strconv.ParseBool(string(bcycle))
	if err != nil {
		return errors.NewServiceErrorBadValue(err, "sequence restore: cycle invalid")
	}
	increment, err := strconv.ParseInt(strings.Trim(string(bincrement), "\""), 10, 64)
	if err != nil {
		return errors.NewServiceErrorBadValue(err, "sequence restore: increment invalid")
	}
	max, err := strconv.ParseInt(strings.Trim(string(bmax), "\""), 10, 64)
	if err != nil {
		return errors.NewServiceErrorBadValue(err, "sequence restore: max invalid")
	}
	min, err := strconv.ParseInt(strings.Trim(string(bmin), "\""), 10, 64)
	if err != nil {
		return errors.NewServiceErrorBadValue(err, "sequence restore: min invalid")
	}
	if filterEval(path, include, exclude, false) {
		remap.remap(b, path, false)
		m := make(map[string]interface{}, 2)
		m[sequences.OPT_CACHE] = cache
		m[sequences.OPT_CYCLE] = cycle
		m[sequences.OPT_START] = start
		m[sequences.OPT_INCR] = increment
		m[sequences.OPT_MAX] = max
		m[sequences.OPT_MIN] = min
		m[sequences.INTERNAL_OPT_INITIAL] = initial
		with := value.NewValue(m)
		p := algebra.NewPathFromElements(path)
		err1 := sequences.CreateSequence(p, with)
		if err1 != nil {
			if err1.Code() == errors.E_SEQUENCE_ALREADY_EXISTS {
				if sequences.DropSequence(p, true) == nil {
					err1 = sequences.CreateSequence(p, with)
				}
			}
			if err1 != nil && !err1.IsWarning() {
				return errors.NewServiceErrorBadValue(err1, "sequence restore")
			}
		}
	}
	return nil
}

var escQuote = regexp.MustCompile(`(\\\\)*(\\\")`)

func getRestoreKeyValue(v []byte, doValue bool) (string, []byte, error) {
	var oState json.KeyState
	json.SetKeyState(&oState, v)
	bkey, err := oState.FindKey("key")
	if err != nil {
		oState.Release()
		return "", nil, err
	}
	var bvalue []byte
	if doValue {
		bvalue, err = oState.FindKey("value")
		if err != nil {
			oState.Release()
			return string(bkey), nil, err
		}
	}
	oState.Release()

	var key string
	err = json.Unmarshal(bkey, &key)
	if err != nil || key == "" {
		return key, bvalue, err
	}

	// replace potential problematic document keys from previous backup/restore that contains
	// (pairs of) multiple escaped quotes with just quotes
	strIdx := escQuote.FindAllStringIndex(key, -1)
	if strIdx != nil && (len(strIdx)%2) == 0 {
		key = escQuote.ReplaceAllString(key, "\"")
	}

	return key, bvalue, nil
}

func doCBORestore(v []byte, b string, include, exclude matcher, remap remapper, systemCollection datastore.Keyspace,
	purge, skipped map[string]bool) errors.Error {

	key, bvalue, err := getRestoreKeyValue(v, true)
	if err != nil {
		if key == "" {
			return errors.NewServiceErrorBadValue(err, "cbo restore: missing key")
		} else if bvalue == nil {
			return errors.NewServiceErrorBadValue(err, "cbo restore: missing value")
		}
		return errors.NewServiceErrorBadValue(err, "cbo restore: invalid key or value")
	}
	if key == "" {
		return errors.NewServiceErrorBadValue(err, "cbo restore: invalid key (empty string)")
	}
	if len(bvalue) < 3 || bvalue[0] != '"' || bvalue[len(bvalue)-1] != '"' {
		return errors.NewServiceErrorBadValue(err, "cbo restore: invalid value")
	}

	parts := strings.Split(key, "::")
	if len(parts) < 3 {
		return errors.NewServiceErrorBadValue(err, fmt.Sprintf("cbo restore: invalid key (parts length %d)", len(parts)))
	} else if len(parts) > 3 {
		// it's possible to have a histogram key that includes '::' in it
		logging.Debugf("doCBORestore: parts %v", parts)
		parts = []string{parts[0], parts[1], strings.Join(parts[2:], "::")}
	}

	path, hasUUID, _, err := dictionary.GetCBOKeyspaceFromKey(parts[len(parts)-1])
	if err != nil {
		return errors.NewServiceErrorBadValue(err, fmt.Sprintf("cbo restore: error getting path from %v", parts[len(parts)-1]))
	}
	fullPath := "default:" + b + "." + path
	p := algebra.ParsePath(fullPath)
	if len(p) != 4 {
		return errors.NewServiceErrorBadValue(err, fmt.Sprintf("cbo restore: invalid key (path length %d)", len(p)))
	}
	if !hasUUID {
		if !filterEval(p, include, exclude, true) {
			return nil
		}

		remap.remap(b, p, true)
	}

	data := make([]byte, base64.StdEncoding.DecodedLen(len(bvalue)-2))
	n, err := base64.StdEncoding.Decode(data, []byte(bvalue[1:len(bvalue)-1]))
	if err != nil {
		return errors.NewServiceErrorBadValue(err, "cbo restore: error decoding value"+":"+key)
	}
	raw, cerr := snappy.Decode(nil, data[:n])
	if cerr != nil {
		return errors.NewServiceErrorBadValue(cerr, "cbo restore: error decoding value"+":"+key)
	}
	val := value.NewValue(raw)

	// get scope/collection for updating (if remapped) and/or filtering (if hasUUID)
	var scope, collection string
	if scv, ok := val.Field("scope"); ok {
		if sc, ok := scv.Actual().(string); ok {
			scope = sc
			if hasUUID && sc != p[2] {
				p[2] = sc
			}
		}
	}
	if cv, ok := val.Field("collection"); ok {
		if c, ok := cv.Actual().(string); ok {
			collection = c
			if hasUUID && c != p[3] {
				p[3] = c
			}
		}
	}

	if hasUUID {
		if !filterEval(p, include, exclude, true) {
			return nil
		}

		remap.remap(b, p, true)
	}

	newPath := algebra.NewPathFromElements(p).SimpleString()

	// MB-75410: statistics may have been backed up for a scope that no longer exists (e.g. it was
	// dropped without its statistics being removed, or it is not part of the restore); skip them
	// rather than failing the whole restore
	uid, err := datastore.GetScopeUid(p[:3]...)
	if err != nil {
		if errors.IsScopeNotFoundError(err) {
			// warn once per keyspace, not for each of its statistics documents
			if !skipped[newPath] {
				logging.Warnf("cbo restore: skipping statistics for %s: scope does not exist", newPath)
				skipped[newPath] = true
			}
			return nil
		}
		return errors.NewServiceErrorBadValue(err, "cbo restore: error determining scope UID")
	}

	if _, ok := purge[newPath]; !ok {
		// ensure we've cleared existing stats
		dictionary.DropDictEntryAndAllCache(newPath, datastore.NULL_QUERY_CONTEXT, false)
		purge[newPath] = true
	}

	// update scope/collection in document if remapped
	if scope != "" && scope != p[2] {
		err1 := val.SetField("scope", p[2])
		if err1 != nil {
			logging.Errorf("cbo restore: error updating scope field for %s", newPath)
			return errors.NewServiceErrorBadValue(err1, fmt.Sprintf("cbo restore: error updating scope field for %s", newPath))
		}
	}
	if collection != "" && collection != p[3] {
		err1 := val.SetField("collection", p[3])
		if err1 != nil {
			logging.Errorf("cbo restore: error updating collection field for %s", newPath)
			return errors.NewServiceErrorBadValue(err1, fmt.Sprintf("cbo restore: error updating collection field for %s", newPath))
		}
	}

	// re-generate document key in case UUID is needed (after remap)
	newp := dictionary.GetCBOStatsPathElems(p)
	key = strings.Replace(key, path, newp[2]+"."+newp[3], 1)
	key = strings.Replace(key, parts[1], uid, 1)

	pairs := make([]value.Pair, 1)
	pairs[0].Name = key
	pairs[0].Value = val
	_, _, errs := systemCollection.Upsert(pairs, datastore.NULL_QUERY_CONTEXT, true)
	if errs != nil && len(errs) > 0 {
		return errs[0]
	}

	return nil
}

func doAusSettingsRestore(v []byte, bucket string, include, exclude matcher, remap remapper) errors.Error {

	var oState json.KeyState
	json.SetKeyState(&oState, v)

	aPath, err := oState.FindKey("identity")
	if err != nil {
		oState.Release()
		return errors.NewServiceErrorBadValue(err, "aus settings restore: identity")
	}

	aEnable, err := oState.FindKey("enable")
	if err != nil {
		oState.Release()
		return errors.NewServiceErrorBadValue(err, "aus settings restore: enable")
	}

	aChange, err := oState.FindKey("change_percentage")
	if err != nil {
		oState.Release()
		return errors.NewServiceErrorBadValue(err, "aus settings restore: change_percentage")
	}

	aTimeout, err := oState.FindKey("update_statistics_timeout")
	if err != nil {
		oState.Release()
		return errors.NewServiceErrorBadValue(err, "aus settings restore: update_statistics_timeout")
	}
	oState.Release()

	path := strings.Trim(string(aPath), "\"")
	if path == "" {
		return errors.NewServiceErrorBadValue(err, "aus settings restore: identity invalid")
	}
	parts := algebra.ParsePath(path)

	// Check for inclusion/ exclusion of the path. If qualifies to be restored, remap the path
	qualifies := filterEval(parts, include, exclude, true)
	if qualifies {
		remap.remap(bucket, parts, true)
	} else {
		return nil
	}

	doc := make(map[string]interface{}, 3)

	if aEnable != nil {
		enable, parseErr := strconv.ParseBool(strings.Trim(string(aEnable), "\""))
		if parseErr != nil {
			return errors.NewServiceErrorBadValue(parseErr, "aus settings restore: enable invalid")
		}
		doc["enable"] = enable
	}

	if aChange != nil {
		changePercentage, parseErr := strconv.ParseInt(strings.Trim(string(aChange), "\""), 10, 0)
		if parseErr != nil {
			return errors.NewServiceErrorBadValue(parseErr, "aus settings restore: change_percentage invalid")
		}
		doc["change_percentage"] = changePercentage
	}

	if aTimeout != nil {
		timeout, parseErr := strconv.ParseInt(strings.Trim(string(aTimeout), "\""), 10, 0)
		if parseErr != nil {
			return errors.NewServiceErrorBadValue(parseErr, "aus settings restore: update_statistics_timeout invalid")
		}
		doc["update_statistics_timeout"] = timeout
	}

	var pair value.Pair
	pair.Name = algebra.PathFromParts(parts...)
	pair.Value = value.NewValue(doc)

	_, _, errs := aus.MutateAusSettings(aus.MOP_UPSERT, pair, datastore.NULL_QUERY_CONTEXT, false)
	if errs != nil && len(errs) > 0 {
		return errs[0]
	}

	return nil
}

// returns the (encoded) name of the restored saved plan, "" if the entry is skipped
func doPlanStabilityRestore(v []byte, b string, include, exclude matcher, remap remapper, systemCollection datastore.Keyspace,
	remapCache *plan.RemapCache) (string, errors.Error) {
	key, bvalue, err := getRestoreKeyValue(v, true)
	if err != nil {
		if key == "" {
			return "", errors.NewServiceErrorBadValue(err, "plan stability restore: missing key")
		} else if bvalue == nil {
			return "", errors.NewServiceErrorBadValue(err, fmt.Sprintf("plan stability restore: missing value for key %v", key))
		}
		return "", errors.NewServiceErrorBadValue(err, "plan stability restore: invalid key or value")
	}

	if key == "" {
		return "", errors.NewServiceErrorBadValue(err, "plan stability restore: invalid key")
	}
	if len(bvalue) < 3 || bvalue[0] != '"' || bvalue[len(bvalue)-1] != '"' {
		return "", errors.NewServiceErrorBadValue(err, "plan stability restore: invalid value")
	}

	data := make([]byte, base64.StdEncoding.DecodedLen(len(bvalue)-2))
	n, err := base64.StdEncoding.Decode(data, []byte(bvalue[1:len(bvalue)-1]))
	if err != nil {
		return "", errors.NewServiceErrorBadValue(err, "plan stability restore: error decoding value"+":"+key)
	}
	raw, cerr := snappy.Decode(nil, data[:n])
	if cerr != nil {
		return "", errors.NewServiceErrorBadValue(cerr, "plan stability restore: error decoding value"+":"+key)
	}

	pValue := value.NewValue(raw)

	ksVal, ok := pValue.Field("keyspaceReferences")
	if !ok || ksVal == nil {
		logging.Errorf("Plan Stability Restore: missing keyspaceReferences for key %s", key)
		return "", errors.NewServiceErrorBadValue(nil, "plan stability restore: missing keyspaceReferences")
	}
	ksrefs, ok := ksVal.Actual().([]interface{})
	if !ok {
		logging.Errorf("Plan Stability Restore: keyspacesReferences for key %s is not an array (%T)", key, ksVal)
		return "", errors.NewServiceErrorBadValue(nil, "plan stability restore: invalid keyspaceReferences")
	}
	// if any of the keyspace references does not pass filter evaluation, skip
	for _, ksref := range ksrefs {
		if keyspace, ok := ksref.(string); ok {
			if !filterEval(savedPlanFilterPath(keyspace), include, exclude, true) {
				logging.Infof("Plan Stability Restore: saved plan %s references keyspace %s, which does not match "+
					"the include/exclude filter; skipping it", key, keyspace)
				return "", nil
			}
		} else {
			logging.Errorf("Plan Stability restore: keyspace %v is not a string (%T), skipping plan stability restore for key %v", ksref, ksref, key)
			return "", errors.NewServiceErrorBadValue(nil,
				fmt.Sprintf("plan stability restore: keyspace reference %v is not a string (%T) for key %v", ksref, ksref, key))
		}
	}
	verifyVal, ok := pValue.Field("verified")
	if ok {
		verified, ok := verifyVal.Actual().(bool)
		if ok && verified {
			// get the original plan
			val, ok := pValue.Field("encoded_plan")
			if !ok {
				logging.Errorf("Plan Stability restore: missing encoded_plan for key %s", key)
				return "", errors.NewServiceErrorBadValue(nil,
					fmt.Sprintf("plan stability restore: missing encoded_plan for key %v", key))
			}
			encoded_plan, ok := val.Actual().(string)
			if !ok {
				logging.Errorf("Plan Stability restore: encoded_plan for key %s is not a string (%T)", key, val)
				return "", errors.NewServiceErrorBadValue(nil,
					fmt.Sprintf("plan stability restore: encoded_plan is not a string for key %v", key))
			}
			prepared, _, err1 := plan.NewPreparedFromEncodedPlan(encoded_plan, true, remapCache)
			if err1 != nil {
				// e.g. an index is missing on the target or its definition has changed: restore the
				// entry as is (unverified) such that plan stability error policy applies when it is used
				logging.Warnf("Plan Stability restore: unable to decode saved plan %v, restoring it unverified: %v",
					key, err1)
				pValue.UnsetField("verified")
			} else if encoded_plan, err = prepared.BuildEncodedPlan(); err == nil {
				// the restored plan is not put in the prepared cache here: the caller evicts the cached
				// plans for the restored names on all query nodes, and the next use loads the restored
				// plan (MB-75645)
				pValue.UnsetField("verified")
				pValue.SetField("encoded_plan", encoded_plan)
			} else {
				logging.Errorf("Plan Stability restore: error building encoded_plan from prepared for key %v, "+
					"restoring it unverified: %v", key, err)
				pValue.UnsetField("verified")
			}
		}
	} else if verification_error, ok := pValue.Field("verification_error"); ok {
		logging.Infof("Plan Stability Restore: entry for key %v had verification error: %v", key, verification_error)
		pValue.UnsetField("verification_error")
	} else if encoded_plan_error, ok := pValue.Field("encoded_plan_error"); ok {
		logging.Infof("Plan Stability Restore: entry for key %v had encoded_plan error: %v", key, encoded_plan_error)
		pValue.UnsetField("encoded_plan_error")
	}

	pairs := make([]value.Pair, 1)
	pairs[0].Name = key
	pairs[0].Value = pValue
	_, _, errs := systemCollection.Upsert(pairs, datastore.NULL_QUERY_CONTEXT, true)
	if errs != nil && len(errs) > 0 {
		return "", errs[0]
	}

	// the (encoded) name of the saved plan, which is also its prepared cache name; the key can not be used,
	// since long names are stored under a UUID key
	var name string
	if nameVal, ok := pValue.Field("name"); ok {
		name, _ = nameVal.Actual().(string)
	}
	if name == "" {
		logging.Warnf("Plan Stability restore: missing name for key %v, cached plans for it are not replaced", key)
	}
	return name, nil
}

// MB-75645: the restored saved plans replace the plans cached under the same names, on this node and on the other
// query nodes: the cached plans are removed, and the next use loads the restored plan (see
// prepareds.EvictRestoredPlans()). A node that does not support it (older version) keeps its cached plans.
// Not covered (narrow windows, no new failure mode): a request still running with an old plan on another node can
// re-plan and save it over the restored saved plan; a node that has not evicted yet (e.g. an older node in a mixed
// version cluster) can distribute its old plan (PUT prepareds/<name>, see distributePrepared()).
func evictRestoredPlans(names []string) {
	if len(names) == 0 {
		return
	}
	prepareds.EvictRestoredPlans(names)
	body, err := json.Marshal(names)
	if err != nil {
		logging.Errorf("Plan Stability restore: unable to encode the names of the restored saved plans: %v", err)
		return
	}
	distributed.RemoteAccess().DoRemoteOps([]string{}, "prepareds_restored", "POST", "", string(body),
		func(warn errors.Error, node string) {
			if warn != nil {
				logging.Warnf("Plan Stability restore: unable to replace the cached plans of the restored saved "+
					"plans on node %v: %v", node, warn)
			}
		}, distributed.NO_CREDS, "")
}

// MB-75645: internal, sent by the node that restored saved plans (see evictRestoredPlans()); the body is the JSON
// array of the (encoded) names of the restored saved plans
func doPreparedsRestored(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	any, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_PREPAREDS

	// http.BasicAuth eats the body, so verify credentials after getting the body.
	body, err1 := ioutil.ReadAll(req.Body)
	defer req.Body.Close()
	err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:prepareds", auth.PRIV_SYSTEM_READ), req, af)
	if err != nil {
		return nil, err
	}
	if err1 != nil {
		return nil, errors.NewAdminBodyError(err1)
	}

	var names []string
	if err1 = json.Unmarshal(body, &names); err1 != nil {
		return nil, errors.NewAdminDecodingError(err1)
	}
	prepareds.EvictRestoredPlans(names)
	return "", nil
}

// doKnowledgeRestore restores one keyspace's worth of knowledge entries (see natural/knowledge)
// from a single element of the "knowledge" backup array, shaped as {"identity":
// "<ns>:<bucket>.<scope>.<collection>", "knowledge": {name: value, ...}} by knowledge.BackupEntries.
//
// Unlike doCBORestore/doPlanStabilityRestore, there is no raw storage key to patch up: knowledge
// entries are addressed purely by keyspace path (see knowledge.CreateKnowledgeBulk), which itself
// resolves that path to the target keyspace's *current* scope/collection UIDs - the same reason
// aus settings restore (doAusSettingsRestore) can restore by identity alone rather than by key.
func doKnowledgeRestore(v []byte, index int, bucket string, include, exclude matcher, remap remapper) errors.Error {
	var oState json.KeyState
	json.SetKeyState(&oState, v)

	aPath, err := oState.FindKey("identity")
	if err != nil {
		oState.Release()
		return errors.NewServiceErrorBadValue(err, fmt.Sprintf("knowledge restore: identity (entry #%d)", index))
	}

	aKnowledge, err := oState.FindKey("knowledge")
	oState.Release()
	if err != nil {
		return errors.NewServiceErrorBadValue(err,
			fmt.Sprintf("knowledge restore: knowledge (entry #%d, identity: %s)", index, aPath))
	}

	path := strings.Trim(string(aPath), "\"")
	if path == "" {
		return errors.NewServiceErrorBadValue(nil,
			fmt.Sprintf("knowledge restore: identity invalid (entry #%d)", index))
	}
	parts := algebra.ParsePath(path)
	if len(parts) != 4 {
		return errors.NewServiceErrorBadValue(nil,
			fmt.Sprintf("knowledge restore: identity %q is not a keyspace path (entry #%d)", path, index))
	}

	// Check for inclusion/exclusion of the path. If it qualifies to be restored, remap the path
	if !filterEval(parts, include, exclude, true) {
		return nil
	}
	remap.remap(bucket, parts, true)

	var fields map[string]interface{}
	if uerr := json.Unmarshal(aKnowledge, &fields); uerr != nil {
		return errors.NewServiceErrorBadValue(uerr,
			fmt.Sprintf("knowledge restore: invalid knowledge value (identity: %s)", path))
	}
	if len(fields) == 0 {
		return nil
	}

	entries := make(map[string]string, len(fields))
	for name, val := range fields {
		s, ok := val.(string)
		if !ok {
			return errors.NewServiceErrorBadValue(nil,
				fmt.Sprintf("knowledge restore: value for entry %q is not a string (identity: %s)", name, path))
		}
		entries[name] = s
	}

	// replace=true: a restore reflects what was captured at backup time, so an entry that already
	// exists under the same name at the target keyspace (e.g. a restore onto a live, already-
	// populated keyspace) is overwritten rather than rejected as a duplicate
	return knowledge.CreateKnowledgeBulk(algebra.NewPathFromElements(parts), entries, true)
}

func doCompletedRequestHistory(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	_, requestId := router.RequestValue(req, "request")

	af.EventTypeId = audit.API_ADMIN_COMPLETED_REQUESTS
	af.Request = requestId

	if req.Method == "GET" {
		err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:completed_requests_history",
			auth.PRIV_SYSTEM_READ), req, af)
		if err != nil {
			return nil, err
		}
		if isInternal {
			// Do not audit internal requests. They are an internal API used
			// only for queries to system:completed_requests, and would cause too
			// many log messages to be generated.
			af.EventTypeId = audit.API_DO_NOT_AUDIT
		}
		userName, err := endpoint.getImpersonate(req)
		if err != nil {
			return nil, err
		}

		i := strings.LastIndexByte(requestId, '-')
		if i == -1 {
			return nil, errors.NewServiceErrorBadValue(nil, "history request id")
		}
		fileNum, e := strconv.ParseUint(requestId[:i], 10, 64)
		if e != nil {
			return nil, errors.NewServiceErrorBadValue(e, "history request id")
		}
		recNum, e := strconv.ParseUint(requestId[i+1:], 10, 64)
		if e != nil {
			return nil, errors.NewServiceErrorBadValue(e, "history request id")
		}
		var rv interface{}
		e = server.RequestsFileStreamRead(fileNum, recNum, 1, userName, func(m map[string]interface{}) bool {
			m["~file"] = fileNum
			rv = m
			return true
		})
		if e != nil && e != io.EOF {
			return nil, errors.NewServiceErrorBadValue(e, "history request")
		}
		return rv, nil
	} else {
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func doCompletedHistoryIndex(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	af.EventTypeId = audit.API_DO_NOT_AUDIT
	err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:completed_requests_history", auth.PRIV_SYSTEM_READ),
		req, af)
	if err != nil {
		return nil, err
	}
	userName, err := endpoint.getImpersonate(req)
	if err != nil {
		return nil, err
	}
	info := server.RequestsFileStreamFileInfo()
	if len(info) == 0 {
		return []string{}, nil
	}
	completed := make([]string, 0, len(info)/2)

	if userName == "" {
		for i := 0; i < len(info); i += 2 {
			completed = append(completed, fmt.Sprintf("%d-%d", info[i], info[i+1]))
		}
	} else {
		for i := 0; i < len(info); i += 2 {
			n := 0
			server.RequestsFileStreamRead(info[i], 0, 0, userName, func(m map[string]interface{}) bool { n++; return true })
			if n > 0 {
				completed = append(completed, fmt.Sprintf("%d-%d", info[i], n))
			}
		}
	}
	return completed, nil
}

func doNaturalChats(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {

	_, chatId := router.RequestValue(req, "chatId")
	af.EventTypeId = audit.API_ADMIN_NATURAL_CHATS
	af.Name = chatId

	err, isInternal := endpoint.verifyCredentialsFromRequest(getPrivileges("system:natural_chats", auth.PRIV_SYSTEM_READ), req, af)
	if err != nil {
		return nil, err
	}
	if isInternal {
		// Do not audit internal requests. They are an internal API used
		// only for queries to system:natural_chats, and would cause too
		// many log messages to be generated.
		af.EventTypeId = audit.API_DO_NOT_AUDIT
	}

	if req.Method == "GET" {
		// "" impersonate indicates an admin request
		impersonate, err1 := endpoint.getImpersonate(req)
		if err1 != nil {
			return nil, err1
		}
		c := natural.GetConversation(chatId)
		if c != nil {
			if ce, ok := c.(*natural.ChatEntry); ok {
				if impersonate != "" {
					err := ce.CheckUser([]string{impersonate})
					if err != nil {
						return nil, err
					}
				}
				return natural.FormatChatEntry(ce), nil
			}
		} else {
			return nil, errors.NewNaturalLanguageRequestError(errors.E_NL_NO_SUCH_CHAT, chatId)
		}
	} else if req.Method == "DELETE" {
		impersonate, err1 := endpoint.getImpersonate(req)
		if err1 != nil {
			return nil, err1
		}
		// "" impersonate indicates an admin request
		var users []string
		if impersonate != "" {
			users = []string{impersonate}
		}
		removed, err := natural.RemoveChat(chatId, users)
		if err != nil {
			return nil, err
		}

		// a chat already removed or paused, possibly by another routine, is no longer there: fail the
		// DELETE so that the node that sent it doesn't count it as deleted
		if !removed {
			return nil, errors.NewNaturalLanguageRequestError(errors.E_NL_NO_SUCH_CHAT, chatId)
		}
		return true, nil
	} else if req.Method == "PATCH" {
		b, err := io.ReadAll(req.Body)
		defer req.Body.Close()
		if err != nil {
			return false, errors.NewServiceErrorBadValue(err, "unable to read request body")
		}

		var body map[string]interface{}
		err = json.Unmarshal(b, &body)
		if err != nil {
			return false, errors.NewServiceErrorBadValue(err, "unable to parse request body as JSON")
		}

		impersonate, err1 := endpoint.getImpersonate(req)
		if err1 != nil {
			return nil, err1
		}

		if t, ok := body["inactivityTimeout"]; ok {

			if timeout, err := natural.ParseChatTimeout(t); err != nil {
				return false, errors.NewServiceErrorBadValue(err, "invalid inactivityTimeout value")
			} else {
				var dscreds []string
				if impersonate != "" {
					dscreds = []string{impersonate}
				}
				err := natural.ProcessAlterChat(chatId, dscreds, timeout)
				if err != nil {
					return false, err
				}
				return true, nil
			}
		}
		return false, errors.NewServiceErrorBadValue(nil, "missing required field: inactivityTimeout")
	}
	return nil, errors.NewServiceErrorHttpMethod(req.Method)
}

func doNaturalChatIndex(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request,
	af *audit.ApiAuditFields) (interface{}, errors.Error) {

	af.EventTypeId = audit.API_DO_NOT_AUDIT
	err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("system:natural_chats", auth.PRIV_SYSTEM_READ), req, af)
	if err != nil {
		return nil, err
	}

	numEntries := natural.CountCoversations()
	chatIds := make([]string, 0, numEntries)

	natural.ForEachConversation(func(chatId string, entry *natural.ChatEntry) bool {
		chatIds = append(chatIds, chatId)
		return true
	}, nil)

	return chatIds, nil
}

func doEncryption(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request, af *audit.ApiAuditFields) (
	interface{}, errors.Error) {
	err, _ := endpoint.verifyCredentialsFromRequest(getPrivileges("", auth.PRIV_SECURITY_READ), req, af)
	if err != nil {
		return nil, err
	}
	if !endpoint.server.Enterprise() {
		return nil, errors.NewEnterpriseFeature("Encryption at rest", "encryption.encryption_at_rest_endpoint")
	}

	encMgr := endpoint.server.EncryptionManager()
	if encMgr == nil {
		return nil, errors.NewEncryptionError(errors.E_NO_ENCRYPTION_MANAGER, nil)
	}

	switch req.Method {
	case "GET":
		allKeys, err := encMgr.GetAllInUseKeys()
		if err != nil {
			return nil, errors.NewServiceErrorBadValue(err, "get in-use encryption keys")
		}

		rv := make(map[string]interface{}, len(allKeys))
		for datatype, keyIDs := range allKeys {
			rv[datatype.String()] = keyIDs
		}

		return map[string]interface{}{"keys.in_use": rv}, nil
	default:
		return nil, errors.NewServiceErrorHttpMethod(req.Method)
	}
}

func doCatalogs(endpoint *HttpEndpoint, w http.ResponseWriter, req *http.Request,
	af *audit.ApiAuditFields) (interface{}, errors.Error) {

	af.EventTypeId = audit.API_ADMIN_CATALOGS

	creds, err, _ := endpoint.verifyCredsFromRequest(getPrivileges("", auth.PRIV_CLUSTER_ADMIN), req, af)
	if err != nil {
		return nil, err
	}
	ds := datastore.GetDatastore()
	cbDs, ok := ds.(datastore.CouchbaseDatastore)
	if !ok {
		return nil, errors.NewDatastoreNotCouchbaseError()
	}

	name := req.FormValue("name")
	// infoFlags: 1=schema, 2=snapshots, 4=files, 7=all
	infoFlags, _ := strconv.ParseUint(req.FormValue("infoFlags"), 0, 64)
	ctx := datastore.NewQueryContextWithCredentials(creds)
	val, err := cbDs.GetCatalogs(ctx, name, infoFlags)
	if err != nil {
		return nil, err
	}

	return val.Actual(), nil
}
