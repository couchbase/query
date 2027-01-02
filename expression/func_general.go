//  Copyright 2021-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/sort"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

// Len

type Len struct {
	UnaryFunctionBase
}

func NewLen(operand Expression) Function {
	rv := &Len{}
	rv.Init("len", operand)

	rv.expr = rv
	return rv
}

func (this *Len) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFunction(this)
}

func (this *Len) Type() value.Type { return value.NUMBER }

func (this *Len) Evaluate(item value.Value, context Context) (value.Value, error) {
	arg, err := this.operands[0].Evaluate(item, context)
	if err != nil {
		return nil, err
	}
	return evaluateLength(arg, false)
}

func (this *Len) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewLen(operands[0])
	}
}

// Multi-byte aware variant

type MBLen struct {
	UnaryFunctionBase
}

func NewMBLen(operand Expression) Function {
	rv := &MBLen{}
	rv.Init("mb_len", operand)
	rv.expr = rv
	return rv
}

func (this *MBLen) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFunction(this)
}

func (this *MBLen) Type() value.Type { return value.NUMBER }

func (this *MBLen) Evaluate(item value.Value, context Context) (value.Value, error) {
	arg, err := this.operands[0].Evaluate(item, context)
	if err != nil {
		return nil, err
	}
	return evaluateLength(arg, true)
}

func (this *MBLen) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewMBLen(operands[0])
	}
}

func evaluateLength(arg value.Value, runes bool) (value.Value, error) {
	switch arg.Type() {
	case value.MISSING:
		return value.MISSING_VALUE, nil
	case value.STRING:
		if runes {
			return value.NewValue(utf8.RuneCountInString(arg.ToString())), nil
		}
		// Size() is the memory used, when the value is annotated (ex: from UNNEST or RAW subquery)
		return value.NewValue(len(arg.ToString())), nil
	case value.OBJECT:
		oa := arg.Actual().(map[string]interface{})
		return value.NewValue(len(oa)), nil
	case value.ARRAY:
		aa := arg.Actual().([]interface{})
		return value.NewValue(len(aa)), nil
	case value.BINARY:
		if b, ok := arg.Actual().([]byte); ok {
			return value.NewValue(len(b)), nil
		}
		return value.NewValue(arg.Size()), nil
	case value.BOOLEAN:
		return value.ONE_VALUE, nil
	case value.NUMBER:
		return value.NewValue(len(arg.ToString())), nil
	}
	return value.NULL_VALUE, nil
}

// Evaluate

type Evaluate struct {
	FunctionBase
}

func NewEvaluate(operands ...Expression) Function {
	rv := &Evaluate{}
	rv.Init("evaluate", operands...)

	rv.expr = rv
	return rv
}

func (this *Evaluate) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFunction(this)
}

func (this *Evaluate) Type() value.Type { return value.OBJECT }

func (this *Evaluate) Evaluate(item value.Value, context Context) (value.Value, error) {
	var stmt string
	var named map[string]value.Value
	var positional value.Values

	null := false
	missing := false
	for i, op := range this.operands {
		arg, err := op.Evaluate(item, context)
		if err != nil {
			return nil, err
		}
		if i == 0 {
			if arg.Type() == value.MISSING {
				missing = true
			} else if arg.Type() != value.STRING {
				null = true
			}
			stmt = arg.ToString()
		} else {
			if arg.Type() == value.OBJECT {
				act := arg.Actual().(map[string]interface{})
				named = make(map[string]value.Value, len(act))
				for k, v := range act {
					named[k] = value.NewValue(v)
				}
			} else if arg.Type() == value.ARRAY {
				act := arg.Actual().([]interface{})
				positional = make(value.Values, 0, len(act))
				for i := range act {
					positional = append(positional, value.NewValue(act[i]))
				}
			} else {
				null = true
			}
		}
	}
	if missing {
		return value.MISSING_VALUE, nil
	} else if null {
		return value.NULL_VALUE, nil
	}

	// only read-only statements are permitted
	pcontext, ok := context.(ParkableContext)
	if !ok {
		return value.NULL_VALUE, nil
	}
	rv, _, err := pcontext.ParkableEvaluateStatement(stmt, named, positional, false, true, false, "")
	if err != nil {
		// to help with diagnosing problems in the provided statement, we return the error encountered and not just the NULL_VALUE
		return value.NULL_VALUE, errors.NewEvaluationError(err, "statement")
	}
	return rv, nil
}

func (this *Evaluate) MinArgs() int { return 1 }

func (this *Evaluate) MaxArgs() int { return 2 }

func (this *Evaluate) Constructor() FunctionConstructor {
	return NewEvaluate
}

func (this *Evaluate) Indexable() bool {
	return false
}

// Finderr

type Finderr struct {
	UnaryFunctionBase
}

func NewFinderr(operand Expression) Function {
	rv := &Finderr{}
	rv.Init("finderr", operand)

	rv.expr = rv
	return rv
}

func (this *Finderr) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFunction(this)
}

func (this *Finderr) Type() value.Type { return value.OBJECT }

func (this *Finderr) Evaluate(item value.Value, context Context) (value.Value, error) {
	arg, err := this.operands[0].Evaluate(item, context)
	if err != nil {
		return nil, err
	} else if arg.Type() == value.MISSING {
		return value.MISSING_VALUE, nil
	} else if arg.Type() != value.STRING && arg.Type() != value.NUMBER {
		return value.NULL_VALUE, nil
	}

	if arg.Type() == value.NUMBER {
		ed := errors.DescribeError(errors.ErrorCode(value.AsNumberValue(arg).Int64()))
		if ed == nil {
			return value.NULL_VALUE, nil
		}
		b, err := json.Marshal(ed)
		if err != nil {
			return value.NULL_VALUE, nil
		}
		m := make(map[string]interface{})
		err = json.Unmarshal(b, &m)
		if err != nil {
			return value.NULL_VALUE, nil
		}
		res := make([]interface{}, 1)
		res[0] = m
		return value.NewValue(res), nil
	} else {
		errs := errors.SearchErrors(arg.ToString())
		if len(errs) == 0 {
			return value.NULL_VALUE, nil
		}
		res := make([]interface{}, 0, len(errs))
		for _, ed := range errs {
			b, err := json.Marshal(ed)
			if err != nil {
				return value.NULL_VALUE, nil
			}
			m := make(map[string]interface{})
			err = json.Unmarshal(b, &m)
			if err != nil {
				return value.NULL_VALUE, nil
			}
			res = append(res, value.NewValue(m))
		}
		return value.NewValue(res), nil
	}
}

func (this *Finderr) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewFinderr(operands[0])
	}
}

func (this *Finderr) Indexable() bool {
	return false
}

// ExtractDDL

const (
	_BUCKET_INFO = 1 << iota
	_SCOPE_INFO
	_COLLECTION_INFO
	_INDEX_INFO
	_SEQUENCE_INFO
	_FUNCTION_INFO
	_PREPARED_INFO
	_CATALOG_INFO
	_KNOWLEDGE_INFO
)

type ExtractDDL struct {
	FunctionBase
}

func NewExtractDDL(operands ...Expression) Function {
	rv := &ExtractDDL{}
	rv.Init("extractddl", operands...)

	rv.expr = rv
	return rv
}

// buildFunctionDDL builds a CREATE FUNCTION DDL statement from function metadata,
// handling unlimited parameters like GetDDLFromDefinition
func buildFunctionDDL(funcVal value.Value, bucket string) string {
	var b strings.Builder

	// Get the nested "functions" object from the system:functions document
	functions, ok := funcVal.Field("functions")
	if !ok {
		return ""
	}

	// Get identity and definition from the functions object
	identity, ok := functions.Field("identity")
	if !ok {
		return ""
	}
	definition, ok := functions.Field("definition")
	if !ok {
		return ""
	}

	// Get function name
	name, ok := identity.Field("name")
	if !ok {
		return ""
	}

	// Build function name with scope if scoped function
	b.WriteString("CREATE OR REPLACE FUNCTION ")
	if bucket != "" {
		// Scoped function
		scope, ok := identity.Field("scope")
		if !ok {
			return ""
		}
		b.WriteRune('`')
		b.WriteString(bucket)
		b.WriteString("`.`")
		b.WriteString(scope.ToString())
		b.WriteString("`.`")
		b.WriteString(name.ToString())
		b.WriteRune('`')
	} else {
		// Global function
		b.WriteRune('`')
		b.WriteString(name.ToString())
		b.WriteRune('`')
	}

	// Handle parameters
	b.WriteRune('(')
	if p, ok := definition.Field("parameters"); ok {
		// Regular parameters exist - iterate through all of them
		for i := 0; ; i++ {
			v, ok := p.Index(i)
			if !ok {
				break
			}
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteRune('`')
			b.WriteString(v.ToString())
			b.WriteRune('`')
		}
	} else {
		// No parameters field - this indicates a variadic function
		b.WriteString("...")
	}
	b.WriteRune(')')

	// Get language
	lang, ok := definition.Field("#language")
	if !ok {
		return ""
	}
	b.WriteString(" LANGUAGE ")
	b.WriteString(strings.ToUpper(lang.ToString()))
	b.WriteString(" AS ")

	// Handle body based on language
	switch lang.ToString() {
	case "inline":
		if text, ok := definition.Field("text"); ok {
			b.WriteString(text.ToString())
		} else {
			return ""
		}
	case "javascript":
		if text, ok := definition.Field("text"); ok {
			// N1QL managed JS UDF: CREATE FUNCTION func() LANGUAGE JAVASCRIPT AS "function func() { ... }";
			textStr := text.String()
			// Remove ALL escape characters, backslashes
			textStr = strings.ReplaceAll(textStr, "\\n", "")
			textStr = strings.ReplaceAll(textStr, "\\t", "")
			textStr = strings.ReplaceAll(textStr, "\\r", "")
			textStr = strings.ReplaceAll(textStr, "\\", "")
			b.WriteString(textStr)
		} else if obj, objOk := definition.Field("object"); objOk {
			if lib, libOk := definition.Field("library"); libOk {
				// Externally managed JS UDF: CREATE FUNCTION func() LANGUAGE JAVASCRIPT AS "objName" AT "libraryName";
				objStr := obj.String()
				// Remove ALL escape characters, backslashes from object name
				objStr = strings.ReplaceAll(objStr, "\\n", "")
				objStr = strings.ReplaceAll(objStr, "\\t", "")
				objStr = strings.ReplaceAll(objStr, "\\r", "")
				objStr = strings.ReplaceAll(objStr, "\\", "")

				libStr := lib.String()
				// Remove ALL escape characters, backslashes from library name
				libStr = strings.ReplaceAll(libStr, "\\n", "")
				libStr = strings.ReplaceAll(libStr, "\\t", "")
				libStr = strings.ReplaceAll(libStr, "\\r", "")
				libStr = strings.ReplaceAll(libStr, "\\", "")

				b.WriteString(objStr)
				b.WriteString(" AT ")
				b.WriteString(libStr)
			} else {
				return ""
			}
		} else {
			return ""
		}
	default:
		return ""
	}

	b.WriteRune(';')
	return b.String()
}

// buildCatalogDDL builds a CREATE CATALOG DDL statement from catalog metadata
func buildCatalogDDL(catVal value.Value) string {
	var b strings.Builder

	name, ok := catVal.Field("name")
	if !ok {
		return ""
	}

	b.WriteString("CREATE CATALOG IF NOT EXISTS `")
	b.WriteString(name.ToString())
	b.WriteString("`")

	// TYPE is required
	if catalogType, ok := catVal.Field("catalogType"); ok {
		b.WriteString(" TYPE `")
		b.WriteString(catalogType.ToString())
		b.WriteString("`")
	}

	// SOURCE is optional
	if source, ok := catVal.Field("catalogSource"); ok && source.ToString() != "" {
		b.WriteString(" SOURCE `")
		b.WriteString(source.ToString())
		b.WriteString("`")
	}

	// AT credential is required
	if credId, ok := catVal.Field("credentialId"); ok {
		credStr := credId.ToString()
		if credStr == "" {
			// NESSIE with out Auth
			b.WriteString(" AT ''")
		} else {
			b.WriteString(" AT `")
			b.WriteString(credId.ToString())
			b.WriteString("`")
		}
	}

	// Build WITH clause for additional parameters using map
	withFields := []string{"uri", "warehouse", "sigv4SigningName", "sigv4SigningRegion", "quotaProjectId"}
	var withParts []string

	for _, field := range withFields {
		if val, ok := catVal.Field(field); ok && val.ToString() != "" {
			withParts = append(withParts, fmt.Sprintf("'%s':'%s'", field, val.ToString()))
		}
	}

	if len(withParts) > 0 {
		b.WriteString(" WITH {")
		for i, part := range withParts {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(part)
		}
		b.WriteString("}")
	}

	b.WriteRune(';')
	return b.String()
}

// buildKnowledgeDDL builds a CREATE OR REPLACE KNOWLEDGE statement from a single
// system:natural_knowledge row.  One statement is emitted per entry rather than a single bulk
// "CREATE OR REPLACE KNOWLEDGE FOR <keyspace> FROM {...}" per collection so that individual
// entries can be replayed, edited or omitted independently.  OR REPLACE is used - matching the
// other DDL this function generates, which is all written to be re-runnable - and is always legal
// here since every stored entry has a name (an omitted name is filled in with a generated one when
// the entry is created).
func buildKnowledgeDDL(kv value.Value, bucket string) string {
	// values are restricted to strings (see semantics.VisitCreateKnowledge), so anything else is a
	// row we can't render as valid DDL and is skipped rather than emitted malformed
	name, ok := kv.Field("name")
	if !ok || name.Type() != value.STRING {
		return ""
	}
	scope, ok := kv.Field("scope")
	if !ok || scope.Type() != value.STRING {
		return ""
	}
	collection, ok := kv.Field("collection")
	if !ok || collection.Type() != value.STRING {
		return ""
	}
	val, ok := kv.Field("value")
	if !ok || val.Type() != value.STRING {
		return ""
	}

	var b strings.Builder
	b.WriteString("CREATE OR REPLACE KNOWLEDGE `")
	b.WriteString(name.ToString())
	b.WriteString("` FOR `")
	b.WriteString(bucket)
	b.WriteString("`.`")
	b.WriteString(scope.ToString())
	b.WriteString("`.`")
	b.WriteString(collection.ToString())
	b.WriteString("` AS ")
	// String() renders the value as a JSON string literal: quoted, with any embedded quotes,
	// backslashes and control characters escaped, which is exactly N1QL's string literal syntax
	b.WriteString(val.String())
	b.WriteRune(';')
	return b.String()
}

func (this *ExtractDDL) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFunction(this)
}

func (this *ExtractDDL) Type() value.Type { return value.ARRAY }

// This relies entirely on the system catalogue permissions to enforce what can and can't be seen: if you could see it in a system
// catalogue query, you can see it in the result of this function
func (this *ExtractDDL) Evaluate(item value.Value, context Context) (value.Value, error) {
	var filter value.Value
	var with value.Value
	var err error

	if len(this.operands) > 0 {
		filter, err = this.operands[0].Evaluate(item, context)
		if err != nil {
			return nil, err
		} else if filter.Type() == value.MISSING {
			return value.MISSING_VALUE, nil
		} else if filter.Type() == value.NULL {
			filter = nil
		} else if filter.Type() != value.STRING {
			return value.NULL_VALUE, nil
		}
	}

	if len(this.operands) > 1 {
		with, err = this.operands[1].Evaluate(item, context)
		if err != nil {
			return nil, err
		} else if with.Type() == value.MISSING {
			return value.MISSING_VALUE, nil
		} else if with.Type() == value.ARRAY {
			// flags on their own may be given as a bare array - EXTRACTDDL('', ['knowledge']) -
			// rather than having to be wrapped up as EXTRACTDDL('', {'flags':['knowledge']})
			with = value.NewValue(map[string]interface{}{"flags": with})
		} else if with.Type() != value.OBJECT {
			return value.NULL_VALUE, nil
		}
	} else {
		with = value.NewValue(map[string]interface{}{})
	}

	// Strip surrounding backticks from filter if present (e.g., '`travel-sample`' -> 'travel-sample')
	filterSpecified := filter != nil && filter.ToString() != ""
	if filterSpecified {
		filterStr := strings.Trim(filter.ToString(), "`")
		if filterStr != "" {
			filter = value.NewValue(filterStr)
		} else {
			filterSpecified = false
		}
	}

	res := make([]interface{}, 0, 32)
	args := make(value.Values, 0, 1)

	var buf strings.Builder
	buf.Grow(128) // Pre-allocate buffer for the initial query
	buf.WriteString("SELECT DISTINCT RAW name FROM system:keyspaces WHERE `namespace` = 'default' AND `bucket` IS NOT VALUED ")
	if filterSpecified {
		buf.WriteString(" AND name LIKE ?")
		args = append(args, filter)
	}
	buf.WriteString(" ORDER BY name")
	stmt := buf.String()
	v, _, err := context.EvaluateStatement(stmt, nil, args, false, true, false, "")
	if err != nil {
		return value.MISSING_VALUE, err
	}
	buckets := v.Actual().([]interface{})

	flags := _BUCKET_INFO | _SCOPE_INFO | _COLLECTION_INFO | _INDEX_INFO | _SEQUENCE_INFO | _FUNCTION_INFO | _PREPARED_INFO |
		_KNOWLEDGE_INFO
	if f, ok := with.Field("flags"); ok {
		if f.Type() == value.STRING {
			f = value.NewValue([]interface{}{f})
		}
		if f.Type() == value.NUMBER {
			flags = int(value.AsNumberValue(f).Int64())
		} else if f.Type() == value.ARRAY {
			act := f.Actual().([]interface{})
			flags = 0
			for i := range act {
				// Elements are value.Values only when the array was built in the statement
				// itself - EXTRACTDDL('b', {'flags':['index']}) - because ArrayConstruct stores
				// the evaluated operands.  An array reaching us any other way holds plain Go
				// values: a parameter (EXTRACTDDL('b', {'flags':$flags})), a document field or a
				// subquery result all arrive unwrapped from JSON.  The original type switch
				// matched value.Value alone, so every one of those spellings reported "Invalid
				// flag" for flags that are in fact valid; normalising first reads both the same
				// way.  See the named-parameter cases in case_extractddl_basic.json.
				switch t := value.NewValue(act[i]); t.Type() {
				case value.STRING:
					switch t.ToString() {
					case "bucket":
						flags |= _BUCKET_INFO
					case "scope":
						flags |= _SCOPE_INFO
					case "collection":
						flags |= _COLLECTION_INFO
					case "index":
						flags |= _INDEX_INFO
					case "sequence":
						flags |= _SEQUENCE_INFO
					case "function":
						flags |= _FUNCTION_INFO
					case "prepared":
						flags |= _PREPARED_INFO
					case "catalog":
						flags |= _CATALOG_INFO
					case "knowledge":
						flags |= _KNOWLEDGE_INFO
					default:
						return value.MISSING_VALUE, errors.NewWarning(fmt.Sprintf("Invalid flag: %v", act[i]))
					}
				default:
					return value.MISSING_VALUE, errors.NewWarning(fmt.Sprintf("Invalid flag: %v", act[i]))
				}
			}
		} else {
			return value.MISSING_VALUE, errors.NewWarning("Invalid flags.")
		}
	}

	// If COLLECTION is requested, CATALOG must be included implicitly
	if flags&_COLLECTION_INFO != 0 {
		flags |= _CATALOG_INFO
	}

	if flags&(_BUCKET_INFO|_SCOPE_INFO|_COLLECTION_INFO|_INDEX_INFO|_SEQUENCE_INFO|_FUNCTION_INFO|_PREPARED_INFO|_CATALOG_INFO|
		_KNOWLEDGE_INFO) == 0 {
		return value.NULL_VALUE, errors.NewWarning("Flags exclude all data.")
	}

	// Check if bucket-related operations are requested but no buckets found
	bucketRelatedFlags := _BUCKET_INFO | _SCOPE_INFO | _COLLECTION_INFO | _INDEX_INFO | _SEQUENCE_INFO | _KNOWLEDGE_INFO
	if len(buckets) == 0 && (flags&bucketRelatedFlags) != 0 {
		// Only return error if ONLY bucket-related flags are requested (no prepared or function flags)
		if (flags & (_PREPARED_INFO | _FUNCTION_INFO)) == 0 { // If neither prepared nor function flags are set
			return value.MISSING_VALUE, errors.NewWarning("No bucket(s) found or missing permissions.")
		}
	}

	// Extract global functions first (independent of buckets), but only when no specific bucket filter is specified
	if flags&_FUNCTION_INFO != 0 && !filterSpecified {
		stmt := "SELECT functions FROM system:functions " +
			"WHERE functions.identity.type = 'global' " +
			"ORDER BY functions.identity.name"
		v, _, err := context.EvaluateStatement(stmt, nil, nil, false, true, false, "")
		if err != nil {
			return value.MISSING_VALUE, err
		}
		globalFunctions := v.Actual().([]interface{})
		for _, gf := range globalFunctions {
			funcVal := value.NewValue(gf)
			if ddl := buildFunctionDDL(funcVal, ""); ddl != "" {
				res = append(res, ddl)
			}
		}
	}

	// Extract catalogs (independent of buckets)
	if flags&_CATALOG_INFO != 0 {
		stmt := "SELECT name, catalogType, catalogSource, credentialId, uri, warehouse, " +
			"sigv4SigningName, sigv4SigningRegion, quotaProjectId " +
			"FROM system:catalogs ORDER BY name"
		v, _, err := context.EvaluateStatement(stmt, nil, nil, false, true, false, "")
		if err != nil {
			return value.MISSING_VALUE, err
		}
		catalogs := v.Actual().([]interface{})
		for _, cat := range catalogs {
			catVal := value.NewValue(cat)
			if ddl := buildCatalogDDL(catVal); ddl != "" {
				res = append(res, ddl)
			}
		}
	}

	var sb, bucketInfoBuf strings.Builder
	for i := range buckets {
		bucketInfoBuf.Reset()
		bucketInfoBuf.Grow(256) // Pre-allocate buffer for bucket info
		bucket := buckets[i].(string)
		posArg := value.Values{value.NewValue(bucket)}

		if flags&_BUCKET_INFO != 0 {
			stmt = "SELECT bucketType, storageBackend, quota.rawRAM ramQuota, replicaNumber, replicaIndex, maxTTL, compressionMode, " +
				"conflictResolutionType, evictionPolicy, threadsNumber, durabilityMinLevel, purgeInterval," +
				"controllers.`flush` AS flushEnabled, magmaSeqTreeDataBlockSize, historyRetentionCollectionDefault," +
				"historyRetentionBytes, historyRetentionSeconds, numVBuckets, autoCompactionSettings.parallelDBAndViewCompaction," +
				"autoCompactionSettings.databaseFragmentationThreshold.percentage AS " +
				"`databaseFragmentationThreshold[percentage]`," +
				"autoCompactionSettings.databaseFragmentationThreshold.size AS `databaseFragmentationThreshold[size]`," +
				"autoCompactionSettings.viewFragmentationThreshold.percentage AS `viewFragmentationThreshold[percentage]`," +
				"autoCompactionSettings.viewFragmentationThreshold.size AS `viewFragmentationThreshold[size]`," +
				"autoCompactionSettings.allowedTimePeriod.fromHour AS `allowedTimePeriod[fromHour]`," +
				"autoCompactionSettings.allowedTimePeriod.fromMinute AS `allowedTimePeriod[fromMinute]`," +
				"autoCompactionSettings.allowedTimePeriod.toHour AS `allowedTimePeriod[toHour]`," +
				"autoCompactionSettings.allowedTimePeriod.toMinute AS `allowedTimePeriod[toMinute]`," +
				"autoCompactionSettings.allowedTimePeriod.abortOutside AS `allowedTimePeriod[abortOutside]`," +
				"autoCompactionSettings.magmaFragmentationPercentage," +
				"CASE WHEN type(autoCompactionSettings) = 'object' THEN TRUE ELSE MISSING END AS autoCompactionDefined" +
				" FROM system:bucket_info USE KEYS[?]"
			v, _, err = context.EvaluateStatement(stmt, nil, posArg, false, true, false, "")
			if err != nil {
				return value.MISSING_VALUE, err
			}
			bucketInfoBuf.WriteString("CREATE BUCKET `")
			bucketInfoBuf.WriteString(bucket)
			bucketInfoBuf.WriteRune('`')
			v, ok := v.Index(0)
			if ok {
				sb.Reset()
				names := make([]string, 27)
				for n, _ := range v.Fields() {
					names = append(names, n)
				}
				sort.Strings(names)
				for _, n := range names {
					fv, ok := v.Field(n)
					if !ok {
						continue
					}
					// don't include default values
					skip := false
					switch n {
					case "bucketType":
						skip = fv.ToString() == "membase"
					case "storageBackend":
						skip = fv.ToString() == "couchstore"
					case "evictionPolicy":
						skip = fv.ToString() == "valueOnly"
					case "replicaNumber":
						skip = value.AsNumberValue(fv).Int64() == 1
					case "compressionMode":
						skip = fv.ToString() == "passive"
					case "threadsNumber":
						skip = value.AsNumberValue(fv).Int64() == 3
					case "maxTTL", "historyRetentionBytes", "historyRetentionSeconds", "numVBuckets":
						skip = value.AsNumberValue(fv).Int64() == 0
					case "conflictResolutionType":
						skip = fv.ToString() == "seqno"
					case "durabilityMinLevel":
						skip = fv.ToString() == "none"
					case "magmaSeqTreeDataBlockSize":
						skip = value.AsNumberValue(fv).Int64() == 4096
					case "historyRetentionCollectionDefault":
						skip = fv.Truth()
					case "databaseFragmentationThreshold[percentage]", "databaseFragmentationThreshold[size]",
						"viewFragmentationThreshold[percentage]", "viewFragmentationThreshold[size]":
						skip = fv.ToString() == "undefined"
					case "replicaIndex":
						skip = fv.Type() != value.NUMBER || value.AsNumberValue(fv).Int64() == 0
					}
					if !skip {
						sb.WriteRune('\'')
						sb.WriteString(n)
						sb.WriteString("':")
						switch {
						case n == "ramQuota":
							sb.WriteString(value.NewValue(value.AsNumberValue(fv).Int64() / util.MiB).ToString())
						case n == "replicaIndex":
							if fv.Truth() {
								sb.WriteRune('1')
							} else {
								sb.WriteRune('0')
							}
						case n == "flushEnabled":
							sb.WriteRune('1')
						case fv.Type() == value.STRING:
							sb.WriteRune('\'')
							sb.WriteString(fv.ToString())
							sb.WriteRune('\'')
						default:
							sb.WriteString(fv.ToString())
						}
						sb.WriteRune(',')
					}
				}
				if sb.Len() > 0 {
					bucketInfoBuf.WriteString(" WITH {")
					bucketInfoBuf.WriteString(sb.String()[:sb.Len()-1])
					bucketInfoBuf.WriteString("}")
				}
			}
			res = append(res, bucketInfoBuf.String()+";")
		}

		if flags&(_SCOPE_INFO|_COLLECTION_INFO) != 0 {
			stmt = "SELECT RAW name FROM system:scopes WHERE `bucket` = ? ORDER BY name"
			v, _, err := context.EvaluateStatement(stmt, nil, posArg, false, true, false, "")
			if err != nil {
				return value.MISSING_VALUE, err
			}
			scopes := v.Actual().([]interface{})
			for j := range scopes {
				scope := scopes[j].(string)
				sb.Reset()
				if flags&_SCOPE_INFO != 0 {
					sb.WriteString("CREATE SCOPE `")
					sb.WriteString(bucket)
					sb.WriteString("`.`")
					sb.WriteString(scope)
					sb.WriteString("`;")
					res = append(res, sb.String())
				}

				if flags&_COLLECTION_INFO != 0 {
					stmt = "SELECT name, maxTTL, catalog, credentialId, `with` FROM system:keyspaces WHERE `bucket` = ? AND `scope` = ? ORDER BY name"
					v, _, err := context.EvaluateStatement(stmt, nil, append(posArg, value.NewValue(scope)), false, true, false, "")
					if err != nil {
						return value.MISSING_VALUE, err
					}
					for k := 0; ; k++ {
						cv, ok := v.Index(k)
						if !ok {
							break
						}
						name, ok := cv.Field("name")
						if !ok {
							return value.NULL_VALUE, nil
						}

						sb.Reset()

						// Check if this is an external collection
						if catalog, ok := cv.Field("catalog"); ok && catalog.ToString() != "" {
							// External collection
							sb.WriteString("CREATE EXTERNAL COLLECTION `")
							sb.WriteString(bucket)
							sb.WriteString("`.`")
							sb.WriteString(scope)
							sb.WriteString("`.`")
							sb.WriteString(name.ToString())
							sb.WriteString("` ON `")
							sb.WriteString(catalog.ToString())
							sb.WriteString("`")
							if credId, ok := cv.Field("credentialId"); ok && credId.ToString() != "" {
								sb.WriteString(" AT `")
								sb.WriteString(credId.ToString())
								sb.WriteString("`")
							}
							// Build WITH clause with proper type handling
							withFields := []struct {
								name     string
								isString bool
							}{
								{"namespace", true},
								{"tableName", true},
								{"snapshotId", true},
								{"snapshotTimestamp", true},
								{"format", true},
								{"parallelScans", false},
							}
							var withParts []string
							for _, wf := range withFields {
								if val, ok := cv.Field(wf.name); ok {
									if wf.isString {
										if val.ToString() != "" {
											withParts = append(withParts, fmt.Sprintf("'%s':'%s'", wf.name, val.ToString()))
										}
									} else {
										withParts = append(withParts, fmt.Sprintf("'%s':%s", wf.name, val.ToString()))
									}
								}
							}
							if len(withParts) > 0 {
								sb.WriteString(" WITH {")
								for i, part := range withParts {
									if i > 0 {
										sb.WriteString(", ")
									}
									sb.WriteString(part)
								}
								sb.WriteString("}")
							}
						} else {
							// Regular collection
							sb.WriteString("CREATE COLLECTION `")
							sb.WriteString(bucket)
							sb.WriteString("`.`")
							sb.WriteString(scope)
							sb.WriteString("`.`")
							sb.WriteString(name.ToString())
							sb.WriteRune('`')
							if maxTTL, ok := cv.Field("maxTTL"); ok {
								sb.WriteString(" WITH {'maxTTL':")
								sb.WriteString(maxTTL.ToString())
								sb.WriteRune('}')
							}
						}
						sb.WriteRune(';')
						res = append(res, sb.String())
					}
				}
			}
		}

		if flags&_INDEX_INFO != 0 {
			stmt = "SELECT RAW CONCAT('CREATE ', CASE WHEN s.`is_primary` THEN 'PRIMARY ' ELSE '' END, 'INDEX `', s.name, '` ON ', k, ks, p, w, ';')" +
				" FROM system:indexes AS s" +
				" LET bid = CONCAT('`',s.bucket_id, '`')," +
				" sid = CONCAT('`', s.scope_id, '`')," +
				" kid = CONCAT('`', s.keyspace_id, '`')," +
				" k = NVL2(bid, CONCAT2('.', bid, sid, kid), kid)," +
				" ks = CASE WHEN s.`is_primary` THEN '' ELSE '(' || CONCAT2(',',s.`index_key`) || ') ' END," +
				" w = CASE WHEN s.`condition` IS VALUED THEN ' WHERE ' || s.`condition` ELSE '' END," +
				" p = CASE WHEN s.`partition` IS VALUED THEN ' PARTITION BY ' || s.`partition` ELSE '' END" +
				" WHERE s.namespace_id = 'default'" +
				" AND s.`using` = 'gsi'" +
				" AND NVL(s.bucket_id,s.keyspace_id) = ?" +
				" ORDER BY s.name"
			v, _, err = context.EvaluateStatement(stmt, nil, posArg, false, true, false, "")
			if err != nil {
				return value.MISSING_VALUE, err
			}
			indices := v.Actual().([]interface{})
			res = append(res, indices...)
		}

		if flags&_SEQUENCE_INFO != 0 {
			// Generate such that the sequence continues from the current point.  Since we don't keep a history of alterations we
			// couldn't ever replay an exact sequence values generated and this approach allows the generated DDL to function with
			// the existing data (at least as well as the active sequence would).
			stmt = "SELECT RAW 'CREATE SEQUENCE '||`path`" +
				"||' START WITH '||TO_STRING(`value`.`~next_block`)" +
				"||' CACHE '||TO_STRING(`cache`)" +
				"||CASE WHEN `cycle` = false THEN ' NO CYCLE' ELSE ' CYCLE' END" +
				"||' INCREMENT BY '||TO_STRING(`increment`)" +
				"||CASE WHEN `min` != -9223372036854775808 THEN ' MINVALUE '||TO_STRING(`min`) ELSE '' END" +
				"||CASE WHEN `max` != 9223372036854775807 THEN ' MAXVALUE '||TO_STRING(`max`) ELSE '' END" +
				"||';'" +
				" FROM system:all_sequences" +
				" WHERE `bucket` = ?" +
				" ORDER BY `path`"
			v, _, err = context.EvaluateStatement(stmt, nil, posArg, false, true, false, "")
			if err != nil {
				return value.MISSING_VALUE, err
			}
			sequences := v.Actual().([]interface{})
			res = append(res, sequences...)
		}

		if flags&_FUNCTION_INFO != 0 {
			// Extract scoped functions for this specific bucket
			stmt = "SELECT functions FROM system:functions " +
				"WHERE functions.identity.type = 'scope' AND functions.identity.`bucket` = ? " +
				"ORDER BY functions.identity.`scope`, functions.identity.name"
			v, _, err = context.EvaluateStatement(stmt, nil, posArg, false, true, false, "")
			if err != nil {
				return value.MISSING_VALUE, err
			}
			scopedFunctions := v.Actual().([]interface{})
			for _, sf := range scopedFunctions {
				funcVal := value.NewValue(sf)
				if ddl := buildFunctionDDL(funcVal, bucket); ddl != "" {
					res = append(res, ddl)
				}
			}
		}

		if flags&_KNOWLEDGE_INFO != 0 {
			// knowledge entries are attached to a collection, so these come last for the bucket:
			// replaying the generated DDL in order creates the collection before its knowledge
			stmt = "SELECT `scope`, `collection`, `name`, `value`" +
				" FROM system:natural_knowledge" +
				" WHERE `bucket` = ?" +
				" ORDER BY `scope`, `collection`, `name`"
			v, _, err = context.EvaluateStatement(stmt, nil, posArg, false, true, false, "")
			if err != nil {
				return value.MISSING_VALUE, err
			}
			for k := 0; ; k++ {
				kv, ok := v.Index(k)
				if !ok {
					break
				}
				if ddl := buildKnowledgeDDL(kv, bucket); ddl != "" {
					res = append(res, ddl)
				}
			}
		}
	}

	if flags&_PREPARED_INFO != 0 {
		// Extract PREPARE statements used to prepare queries
		// Use DISTINCT on name to avoid duplicates from multiple cluster nodes
		// Include queryContext so that the prepared statement can be correctly recreated
		stmt = "SELECT DISTINCT RAW {name, statement, queryContext} " +
			"FROM system:prepareds " +
			"ORDER BY name"
		v, _, err := context.EvaluateStatement(stmt, nil, nil, false, true, false, "")
		if err != nil {
			return value.MISSING_VALUE, err
		}
		prepareds := v.Actual().([]interface{})
		for _, p := range prepareds {
			pv := value.NewValue(p)
			stmtVal, ok := pv.Field("statement")
			if !ok {
				continue
			}
			stmtStr := stmtVal.ToString()
			if qc, ok := pv.Field("queryContext"); ok && qc.Type() == value.STRING && qc.ToString() != "" {
				stmtStr = stmtStr + " /* query_context: " + qc.ToString() + " */"
			}
			res = append(res, stmtStr)
		}
	}

	return value.NewValue(res), nil
}

func (this *ExtractDDL) Constructor() FunctionConstructor {
	return NewExtractDDL
}

func (this *ExtractDDL) Indexable() bool {
	return false
}

func (this *ExtractDDL) MinArgs() int {
	return 1
}

func (this *ExtractDDL) MaxArgs() int {
	return 2
}

// IndexInfo

type IndexInfo struct {
	FunctionBase
}

func NewIndexInfo(operands ...Expression) Function {
	rv := &IndexInfo{}
	rv.Init("indexinfo", operands...)

	rv.expr = rv
	rv.setVolatile()
	return rv
}

func (this *IndexInfo) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFunction(this)
}

func (this *IndexInfo) Type() value.Type { return value.ARRAY }

// Arguments are (index, bucket[, scope[, collection]]) -- scope and collection default to
// "_default" when omitted.
//
// This relies entirely on the system catalogue permissions to enforce what can and can't be seen: if the
// caller cannot see the index via system:indexes, they cannot see it via this function either.
func (this *IndexInfo) Evaluate(item value.Value, context Context) (value.Value, error) {
	args := make(value.Values, len(this.operands))
	missing := false
	null := false

	for i, op := range this.operands {
		arg, err := op.Evaluate(item, context)
		if err != nil {
			return nil, err
		} else if arg.Type() == value.MISSING {
			missing = true
		} else if arg.Type() != value.STRING {
			null = true
		} else {
			args[i] = arg
		}
	}

	if missing {
		return value.MISSING_VALUE, nil
	} else if null {
		return value.NULL_VALUE, nil
	}

	ic, ok := context.(interface {
		IndexInfo(bucket, scope, collection, index string) (value.Value, error)
	})
	if !ok {
		return value.NULL_VALUE, nil
	}

	scope := "_default"
	if len(args) > 2 {
		scope = args[2].ToString()
	}
	collection := "_default"
	if len(args) > 3 {
		collection = args[3].ToString()
	}

	res, err := ic.IndexInfo(args[1].ToString(), scope, collection, args[0].ToString())
	if err != nil {
		return nil, err
	} else if res == nil {
		return value.NULL_VALUE, nil
	}

	return res, nil
}

func (this *IndexInfo) Constructor() FunctionConstructor {
	return NewIndexInfo
}

func (this *IndexInfo) Indexable() bool {
	return false
}

// No Privileges() override: PRIV_QUERY_LIST_INDEX/PRIV_QUERY_SELECT always need a concrete
// bucket/scope/collection target to produce a valid permission check, which isn't known
// statically here. The actual authorization happens at Evaluate() time in
// execution.Context.IndexInfo, once the resolved path is known -- mirroring how
// system:indexes' canRead/canListIndexes authorize each row.

func (this *IndexInfo) MinArgs() int { return 2 }

func (this *IndexInfo) MaxArgs() int { return 4 }

type SanitizeStatement struct {
	FunctionBase
}

func NewSanitizeStatement(operands ...Expression) Function {
	rv := &SanitizeStatement{}
	rv.Init("sanitize_statement", operands...)
	rv.expr = rv
	return rv
}

func (this *SanitizeStatement) Accept(visitor Visitor) (interface{}, error) {
	return visitor.VisitFunction(this)
}

func (this *SanitizeStatement) Type() value.Type { return value.OBJECT }

func (this *SanitizeStatement) Evaluate(item value.Value, context Context) (value.Value, error) {
	var stmt string
	if len(this.operands) > 0 {
		arg, err := this.operands[0].Evaluate(item, context)
		if err != nil {
			return nil, err
		} else if arg.Type() == value.MISSING {
			return value.MISSING_VALUE, nil
		} else if arg.Type() != value.STRING {
			return value.NULL_VALUE, nil
		}
		stmt = arg.ToString()
	} else {
		return value.NULL_VALUE, nil
	}

	strStmt, paramMap, err := context.SanitizeStatement(stmt)
	if err != nil {
		return nil, err
	}

	rv := value.NewValue(map[string]interface{}{
		"statement":     strStmt,
		"parametersMap": paramMap,
	})

	return rv, nil
}

func (this *SanitizeStatement) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewSanitizeStatement(operands...)
	}
}

func (this *SanitizeStatement) MaxArgs() int {
	return 1
}

func (this *SanitizeStatement) MinArgs() int {
	return 1
}
