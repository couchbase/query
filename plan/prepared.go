//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package plan

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/ioutil"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

const (
	_PLAN_VERSION_DUMMY        = -1                   // unused, e.g. for SubqueryPlans
	_PLAN_VERSION_ORDER_OFFSET = util.PLAN_VERSION_72 // Order with Offset behavioral change
)

type Prepared struct {
	Operator
	signature       value.Value
	name            string
	encoded_plan    string
	text            string
	reqType         string
	indexApiVersion int
	featureControls uint64
	namespace       string
	queryContext    string
	tenant          string
	useFts          bool
	useCBO          bool
	autoPrepared    bool      // plan was cached by auto prepare rather than an explicit PREPARE
	preparedTime    time.Time // time the plan was generated
	optimHints      *algebra.OptimHints

	indexScanKeyspaces map[string]bool
	indexers           []idxVersion // for reprepare checking
	keyspaces          []ksVersion
	metadataLock       sync.RWMutex // for indexers, keyspaces: the first execution of a subquery adds to them
	subqueryPlans      *algebra.SubqueryPlans
	txPrepareds        map[string]*Prepared
	planVersion        int

	userAgent  string
	users      string
	remoteAddr string
	reprepared bool
	txPlan     bool // planned with the keyspaces that the transaction has changed
	sync.RWMutex
}

type idxVersion struct {
	indexer datastore.Indexer
	version uint64
}

type ksVersion struct {
	ksMeta  datastore.KeyspaceMetadata
	version uint64
}

func NewPrepared(operator Operator, signature value.Value, indexScanKeyspaces map[string]bool,
	optimHints *algebra.OptimHints) *Prepared {

	var planVersion int
	if operator != nil {
		// only set planVersion if a valid plan is provided
		planVersion = util.PLAN_VERSION
	}
	return &Prepared{
		Operator:           operator,
		signature:          signature,
		optimHints:         optimHints,
		indexScanKeyspaces: indexScanKeyspaces,
		planVersion:        planVersion,
	}
}

func NewPreparedFromEncodedPlan(prepared_stmt string) (*Prepared, []byte, errors.Error) {
	prepared := NewPrepared(nil, nil, nil, nil)
	decoded, err := base64.StdEncoding.DecodeString(prepared_stmt)
	if err != nil {
		return prepared, nil, errors.NewPreparedDecodingError(err)
	}
	var buf bytes.Buffer
	buf.Write(decoded)
	reader, err := gzip.NewReader(&buf)
	if err != nil {
		return prepared, nil, errors.NewPreparedDecodingError(err)
	}
	prepared_bytes, err := ioutil.ReadAll(reader)
	if err != nil {
		return prepared, nil, errors.NewPreparedDecodingError(err)
	}
	err = prepared.unmarshalInternal(prepared_bytes)
	if err != nil {
		return prepared, prepared_bytes, errors.NewUnrecognizedPreparedError(err)
	}

	return prepared, nil, nil
}

func (this *Prepared) MarshalJSON() ([]byte, error) {
	return json.Marshal(this.MarshalBase(nil))
}

func (this *Prepared) MarshalBase(f func(map[string]interface{})) map[string]interface{} {
	r := make(map[string]interface{}, 5)
	this.marshalInternal(r)
	if f != nil {
		f(r)
	}
	return r
}

func (this *Prepared) marshalInternal(r map[string]interface{}) {
	r["operator"] = this.Operator
	r["signature"] = this.signature
	r["name"] = this.name
	r["encoded_plan"] = this.encoded_plan
	r["text"] = this.text
	r["indexApiVersion"] = this.indexApiVersion
	r["featureControls"] = this.featureControls
	r["namespace"] = this.namespace
	r["queryContext"] = this.queryContext
	r["reqType"] = this.reqType
	r["planPreparedTime"] = this.preparedTime.Format(util.DEFAULT_FORMAT)

	if this.userAgent != "" {
		if this.reprepared {
			r["creatingUserAgent"] = this.userAgent
		} else {
			r["userAgent"] = this.userAgent
		}
	}
	if this.users != "" {
		r["users"] = this.users
	}
	if this.remoteAddr != "" {
		r["remoteAddr"] = this.remoteAddr
	}
	if this.useFts {
		r["useFts"] = this.useFts
	}
	if this.useCBO {
		r["useCBO"] = this.useCBO
	}
	if this.autoPrepared {
		r["autoPrepared"] = this.autoPrepared
	}
	if len(this.indexScanKeyspaces) > 0 {
		r["indexScanKeyspaces"] = this.IndexScanKeyspaces()
	}
	if this.optimHints != nil {
		r["optimizer_hints"] = this.optimHints
	}
}

func (this *Prepared) UnmarshalJSON(body []byte) error {
	return this.unmarshalInternal(body)
}

func (this *Prepared) unmarshalInternal(body []byte) error {
	var _unmarshalled struct {
		Operator           json.RawMessage        `json:"operator"`
		Signature          json.RawMessage        `json:"signature"`
		Name               string                 `json:"name"`
		EncodedPlan        string                 `json:"encoded_plan"`
		Text               string                 `json:"text"`
		ReqType            string                 `json:"reqType"`
		ApiVersion         int                    `json:"indexApiVersion"`
		FeatureControls    uint64                 `json:"featureControls"`
		Namespace          string                 `json:"namespace"`
		QueryContext       string                 `json:"queryContext"`
		UseFts             bool                   `json:"useFts"`
		UseCBO             bool                   `json:"useCBO"`
		AutoPrepared       bool                   `json:"autoPrepared"`
		IndexScanKeyspaces map[string]interface{} `json:"indexScanKeyspaces"`
		Version            int                    `json:"planVersion"`
		OptimHints         json.RawMessage        `json:"optimizer_hints"`
		PreparedTime       string                 `json:"planPreparedTime"`
		UserAgent          string                 `json:"userAgent"`
		CreatingUserAgent  string                 `json:"creatingUserAgent"`
		Users              string                 `json:"users"`
		RemoteAddr         string                 `json:"remoteAddr"`
	}

	var op_type struct {
		Operator string `json:"#operator"`
	}

	err := json.Unmarshal(body, &_unmarshalled)
	if err != nil {
		return err
	}

	err = json.Unmarshal(_unmarshalled.Operator, &op_type)
	if err != nil {
		return err
	}

	if _unmarshalled.ApiVersion < datastore.INDEX_API_MIN {
		_unmarshalled.ApiVersion = datastore.INDEX_API_MIN
	} else if _unmarshalled.ApiVersion > datastore.INDEX_API_MAX {
		_unmarshalled.ApiVersion = datastore.INDEX_API_MAX
	}

	// MB-65750 json.RawMessage is not a []byte to NewValue(), which would make the signature
	// a string holding its JSON: pass it as []byte so that it is parsed
	if len(_unmarshalled.Signature) > 0 {
		this.signature = value.NewValue([]byte(_unmarshalled.Signature))
	}
	this.name = _unmarshalled.Name
	this.encoded_plan = _unmarshalled.EncodedPlan
	this.text = _unmarshalled.Text
	this.reqType = _unmarshalled.ReqType
	this.indexApiVersion = _unmarshalled.ApiVersion
	this.featureControls = _unmarshalled.FeatureControls
	this.namespace = _unmarshalled.Namespace
	this.queryContext = _unmarshalled.QueryContext
	this.useFts = _unmarshalled.UseFts
	this.useCBO = _unmarshalled.UseCBO
	this.autoPrepared = _unmarshalled.AutoPrepared
	this.planVersion = _unmarshalled.Version

	if _unmarshalled.PreparedTime != "" {
		prepTime, err := time.Parse(util.DEFAULT_FORMAT, _unmarshalled.PreparedTime)
		if err != nil {
			return err
		}
		this.preparedTime = prepTime
	} else {
		// MB-65207 empty planPreparedTime field causes unmarshal to fail
		this.preparedTime = util.Now().ToTime()
	}

	if _unmarshalled.UserAgent != "" {
		this.userAgent = _unmarshalled.UserAgent
	}
	if _unmarshalled.CreatingUserAgent != "" {
		this.userAgent = _unmarshalled.CreatingUserAgent
		this.reprepared = true
	}
	this.users = _unmarshalled.Users
	this.remoteAddr = _unmarshalled.RemoteAddr
	if len(_unmarshalled.IndexScanKeyspaces) > 0 {
		this.indexScanKeyspaces = make(map[string]bool, len(_unmarshalled.IndexScanKeyspaces))
		for ks, v := range _unmarshalled.IndexScanKeyspaces {
			this.indexScanKeyspaces[ks] = v.(bool)
		}
	}
	if len(_unmarshalled.OptimHints) > 0 {
		this.optimHints, err = unmarshalOptimHints(_unmarshalled.OptimHints)
		if err != nil {
			return err
		}
	}

	planContext := newPlanContext(nil)
	this.Operator, err = MakeOperator(op_type.Operator, _unmarshalled.Operator, planContext)

	return err
}

func (this *Prepared) Signature() value.Value {
	return this.signature
}

func (this *Prepared) Name() string {
	return this.name
}

func (this *Prepared) SetName(name string) {
	this.name = name
}

func (this *Prepared) Text() string {
	return this.text
}

// Whether the statement has a password or another secret: it is in the text, the plan and the encoded plan
func (this *Prepared) Sensitive() bool {
	return util.IsSensitivePrepared(this.reqType, this.text)
}

// For the logs: all strings are redacted, the statement may be in one (an argument of a function)
func (this *Prepared) RedactedText() string {
	if !this.Sensitive() {
		return this.text
	}
	return util.RedactSensitiveStatement(this.text, true)
}

func (this *Prepared) SetText(text string) {
	this.text = text
}

func (this *Prepared) AutoPrepared() bool {
	return this.autoPrepared
}

func (this *Prepared) SetAutoPrepared(autoPrepared bool) {
	this.autoPrepared = autoPrepared
}

func (this *Prepared) Type() string {
	return this.reqType
}

func (this *Prepared) SetType(reqType string) {
	this.reqType = reqType
}

func (this *Prepared) IndexApiVersion() int {
	return this.indexApiVersion
}

func (this *Prepared) SetIndexApiVersion(indexApiVersion int) {
	this.indexApiVersion = indexApiVersion
}

func (this *Prepared) FeatureControls() uint64 {
	return this.featureControls
}

func (this *Prepared) SetFeatureControls(featureControls uint64) {
	this.featureControls = featureControls
}

func (this *Prepared) Namespace() string {
	return this.namespace
}

func (this *Prepared) SetNamespace(namespace string) {
	this.namespace = namespace
}

func (this *Prepared) QueryContext() string {
	return this.queryContext
}

func (this *Prepared) SetQueryContext(queryContext string) {
	this.queryContext = queryContext
	if queryContext != "" {
		path := algebra.ParseQueryContext(queryContext)
		if len(path) > 1 {
			this.tenant = path[1]
		}
	}
}

func (this *Prepared) SetUserAgent(userAgent string) {
	this.userAgent = userAgent
}

func (this *Prepared) UserAgent() string {
	return this.userAgent
}

func (this *Prepared) SetUsers(users string) {
	this.users = users
}

func (this *Prepared) Users() string {
	return this.users
}

func (this *Prepared) SetRemoteAddr(remoteAddr string) {
	this.remoteAddr = remoteAddr
}

func (this *Prepared) RemoteAddr() string {
	return this.remoteAddr
}

func (this *Prepared) SetReprepared(reprepared bool) {
	this.reprepared = reprepared
}

func (this *Prepared) Reprepared() bool {
	return this.reprepared
}

// OwnStrings makes the prepared statement keep its own copy of the strings that come from
// the request. They can be zero-copy slices of the request body, and a cached plan would
// otherwise keep the whole body (including every parameter sent with it) alive.
func (this *Prepared) OwnStrings() {
	this.name = strings.Clone(this.name)
	this.text = strings.Clone(this.text)
	this.namespace = strings.Clone(this.namespace)
	this.queryContext = strings.Clone(this.queryContext)
	this.tenant = strings.Clone(this.tenant)

	// a client can send an encoded plan with the request only when encoded plans are enabled
	if util.IsFeatureEnabled(util.GetN1qlFeatureControl(), util.N1QL_ENCODED_PLAN) {
		this.encoded_plan = strings.Clone(this.encoded_plan)
	}
}

func (this *Prepared) Tenant() string {
	return this.tenant
}

func (this *Prepared) UseFts() bool {
	return this.useFts
}

func (this *Prepared) SetUseFts(useFts bool) {
	this.useFts = useFts
}

func (this *Prepared) UseCBO() bool {
	return this.useCBO
}

func (this *Prepared) SetUseCBO(useCBO bool) {
	this.useCBO = useCBO
}

func (this *Prepared) EncodedPlan() string {
	return this.encoded_plan
}

func (this *Prepared) SetEncodedPlan(encoded_plan string) {
	this.encoded_plan = encoded_plan
}

// only valid once the plan has been verified; reprepare() only verifies with N1QL_IGNORE_IDXR_META bit set
func (this *Prepared) HasSeqScan() bool {
	this.metadataLock.RLock()
	defer this.metadataLock.RUnlock()
	for _, idx := range this.indexers {
		if idx.indexer.Name() == datastore.SEQ_SCAN {
			return true
		}
	}
	return false
}

func (this *Prepared) BuildEncodedPlan() (string, error) {
	var b bytes.Buffer

	r := make(map[string]interface{}, 5)
	r["planVersion"] = this.planVersion
	this.marshalInternal(r)
	json_bytes, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	w := gzip.NewWriter(&b)
	w.Write(json_bytes)
	w.Close()
	str := base64.StdEncoding.EncodeToString(b.Bytes())
	this.encoded_plan = str
	return str, nil
}

func (this *Prepared) MismatchingEncodedPlan(encoded_plan string) bool {
	return this.encoded_plan != encoded_plan
}

func (this *Prepared) OptimHints() *algebra.OptimHints {
	return this.optimHints
}

func (this *Prepared) SetIndexScanKeyspaces(ik map[string]bool) {
	this.indexScanKeyspaces = ik
}

func (this *Prepared) IndexScanKeyspaces() (rv map[string]interface{}) {
	if len(this.indexScanKeyspaces) > 0 {
		rv = make(map[string]interface{}, len(this.indexScanKeyspaces))
		for ks, v := range this.indexScanKeyspaces {
			rv[ks] = v
		}
	}
	return rv
}

func (this *Prepared) addIndexer(indexer datastore.Indexer) errors.Error {
	indexer.Refresh()
	version := indexer.MetadataVersion()
	noChanges := util.IsFeatureEnabled(util.GetN1qlFeatureControl(), util.N1QL_IGNORE_IDXR_META)
	this.metadataLock.Lock()
	defer this.metadataLock.Unlock()
	for i, idx := range this.indexers {
		if idx.indexer.Name() == indexer.Name() &&
			datastore.IndexerQualifiedKeyspacePath(idx.indexer) == datastore.IndexerQualifiedKeyspacePath(indexer) {
			this.indexers[i].indexer = indexer
			// any indexer metadata version change and we return false for force a re-prepare
			rv := noChanges || this.indexers[i].version == version
			this.indexers[i].version = version
			if !rv {
				return errors.NewPlanVerificationError(fmt.Sprintf("Metadata version changed for the indexer: %s", indexer.Name()), nil)
			}
			return nil
		}
	}
	this.indexers = append(this.indexers, idxVersion{indexer, version})
	return nil
}

func (this *Prepared) addKeyspaceMetadata(ksMeta datastore.KeyspaceMetadata) {
	version := ksMeta.MetadataVersion()
	this.metadataLock.Lock()
	defer this.metadataLock.Unlock()
	for i, ks := range this.keyspaces {
		if ks.ksMeta.MetadataId() == ksMeta.MetadataId() {
			this.keyspaces[i].ksMeta = ksMeta
			this.keyspaces[i].version = version
			return
		}
	}
	this.keyspaces = append(this.keyspaces, ksVersion{ksMeta, version})
}

func (this *Prepared) MetadataCheck() bool {
	this.metadataLock.RLock()
	defer this.metadataLock.RUnlock()

	// check that metadata is the same for the indexers involved
	for _, idx := range this.indexers {
		idx.indexer.Refresh()
		if idx.indexer.MetadataVersion() != idx.version {
			return false
		}
	}

	// now check that metadata is good for the namespaces involved
	// if the bucket has been deleted, the version is expected to be different
	for _, ks := range this.keyspaces {
		if ks.ksMeta.MetadataVersion() != ks.version {
			return false
		}
	}
	return true
}

// verify prepared+subquery plans
func (this *Prepared) Verify() errors.Error {
	err := this.Operator.verify(this)
	if err == nil {
		subqueryPlans := this.GetSubqueryPlans(false)
		if subqueryPlans != nil {
			// Verify subquery plans
			verifyF := func(key *algebra.Select, options uint32, plan, isk interface{}) (bool, bool) {
				var local bool
				var subqerr errors.Error
				if qp, ok := plan.(*QueryPlan); ok {
					subqerr = qp.PlanOp().verify(this)
				}
				err = subqerr
				return subqerr == nil, local
			}
			subqueryPlans.ForEach(nil, uint32(0), true, verifyF)
		}
	}
	return err
}

func (this *Prepared) PlanVersion() int {
	return this.planVersion
}

func (this *Prepared) SetDummyPlanVersion() {
	this.planVersion = _PLAN_VERSION_DUMMY
}

// Subquery plans of prepared statement
func (this *Prepared) GetSubqueryPlans(init bool) *algebra.SubqueryPlans {
	this.RLock()
	subqueryPlans := this.subqueryPlans
	this.RUnlock()

	if subqueryPlans == nil && init {
		this.Lock()
		subqueryPlans = this.subqueryPlans
		if subqueryPlans == nil {
			subqueryPlans = algebra.NewSubqueryPlans()
			this.subqueryPlans = subqueryPlans
		}
		this.Unlock()
	}
	return subqueryPlans
}

const (
	_TX_PREPAREDS = 16 // transaction plans kept: one for each set of changed keyspaces
)

func (this *Prepared) SetTxPrepared(txPrepared *Prepared, hashCode string) {
	if hashCode == "" {
		return
	}
	this.Lock()
	defer this.Unlock()
	if _, ok := this.txPrepareds[hashCode]; !ok && len(this.txPrepareds) >= _TX_PREPAREDS {
		// make room, any will do
		for h, _ := range this.txPrepareds {
			delete(this.txPrepareds, h)
			break
		}
	}
	if this.txPrepareds == nil {
		this.txPrepareds = make(map[string]*Prepared, 4)
	}
	this.txPrepareds[hashCode] = txPrepared
}

func (this *Prepared) RemoveTxPrepared(txPrepared *Prepared, hashCode string) {
	this.Lock()
	if this.txPrepareds[hashCode] == txPrepared {
		delete(this.txPrepareds, hashCode)
	}
	this.Unlock()
}

// The statement, and so its subqueries, are planned with the keyspaces that the transaction has changed

func (this *Prepared) SetTxPlan(txPlan bool) {
	this.txPlan = txPlan
}

func (this *Prepared) IsTxPlan() bool {
	return this.txPlan
}

func (this *Prepared) GetTxPrepared(deltaKeyspaces map[string]bool) (*Prepared, string) {
	hashCode := this.txHashCode(deltaKeyspaces)
	if hashCode == "" {
		if this.Type() != "DELETE" {
			return this, ""
		}
		hashCode = "(delete)"
	}

	this.RLock()
	defer this.RUnlock()
	prepared, _ := this.txPrepareds[hashCode]
	return prepared, hashCode
}

func (this *Prepared) TxPrepared() (rv map[string]interface{}, rvp map[string]interface{}) {
	if len(this.txPrepareds) == 0 {
		return
	}
	this.RLock()
	defer this.RUnlock()
	rv = make(map[string]interface{}, len(this.txPrepareds))
	rvp = make(map[string]interface{}, len(this.txPrepareds))
	i := 1
	for _, p := range this.txPrepareds {
		plan := p.EncodedPlan()
		isks := p.IndexScanKeyspaces()
		if plan != "" && len(isks) > 0 {
			key := "p" + strconv.Itoa(i)
			i++
			rv[key] = map[string]interface{}{
				"plan":               plan,
				"indexScanKeyspaces": isks,
			}
			b, _ := json.Marshal(p.Operator)
			rvp[key] = map[string]interface{}{
				"plan":               b,
				"indexScanKeyspaces": isks,
			}
		}
	}
	return
}

// The keyspaces of the statement that the transaction has changed

func (this *Prepared) txHashCode(deltaKeyspaces map[string]bool) string {
	var names []string
	for ks, _ := range this.indexScanKeyspaces {
		if _, ok := deltaKeyspaces[ks]; ok {
			names = append(names, ks)
		}
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

func (this *Prepared) SetPreparedTime(time time.Time) {
	this.preparedTime = time
}

func (this *Prepared) PreparedTime() time.Time {
	return this.preparedTime
}

// Generates subquery plan information for all subquery plans stored in the Prepared object
// for its system:prepareds entry
func (this *Prepared) GetSubqueryPlansEntry() map[string]interface{} {
	subqueryPlans := this.GetSubqueryPlans(false)

	if subqueryPlans != nil {
		index := 1
		rv := make(map[string]interface{}, 0)

		// Iterate through the subquery plans and create the entry
		verifyF := func(key *algebra.Select, options uint32, splan, isk interface{}) (bool, bool) {
			var sqOperator Operator

			if qp, ok := splan.(*QueryPlan); ok {
				sqOperator = qp.PlanOp()
			}

			entryKey := "sq" + strconv.Itoa(index)
			entry := map[string]interface{}{
				"plan":     value.NewMarshalledValue(sqOperator),
				"subquery": key.String(),
			}

			// process index scan keyspaces since value.Value creation not supported for map[string]bool type
			if i, ok := isk.(map[string]bool); ok {
				if len(i) > 0 {
					isksEntry := make(map[string]interface{}, len(i))

					for ks, v := range i {
						isksEntry[ks] = v
					}
					entry["indexScanKeyspaces"] = isksEntry
				}
			}

			rv[entryKey] = entry
			index++

			return true, false
		}

		subqueryPlans.ForEach(nil, uint32(0), true, verifyF)

		return rv
	}

	return nil
}
