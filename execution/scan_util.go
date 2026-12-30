//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package execution

import (
	"fmt"
	"math"

	"github.com/couchbase/query/algebra"
	"github.com/couchbase/query/datastore"
	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/expression"
	"github.com/couchbase/query/plan"
	"github.com/couchbase/query/util"
	"github.com/couchbase/query/value"
)

func evalOne(expr expression.Expression, context *opContext, parent value.Value) (v value.Value, empty bool, e error) {
	if expr != nil {
		v, e = expr.Evaluate(parent, context)
	}

	if e != nil {
		return nil, false, e
	}

	if v != nil && (v.Type() == value.NULL || v.Type() == value.MISSING) && expr.Value() == nil {
		return nil, true, e
	}

	return
}

func eval(cx expression.Expressions, context *opContext, parent value.Value) (value.Values, bool, error) {
	if cx == nil {
		return nil, false, nil
	}

	var e error
	var empty bool
	cv := make(value.Values, len(cx))

	for i, expr := range cx {
		cv[i], empty, e = evalOne(expr, context, parent)
		if e != nil || empty {
			return nil, empty, e
		}
	}

	return cv, false, nil
}

func notifyConn(stopchannel datastore.StopChannel) {
	// TODO we should accrue channel or service time here
	select {
	case stopchannel <- false:
	default:
	}
}

func evalLimitOffset(expr expression.Expression, parent value.Value, defval int64, covering bool, context *opContext) (val int64) {
	if expr != nil {
		val, e := expr.Evaluate(parent, context)
		if e == nil && val.Type() == value.NUMBER {
			if n, ok := exactInt64(val); ok {
				return n
			}
			return value.AsNumberValue(val).Int64()
		}
	}

	return defval
}

// Negative LIMIT can be overflow of limit + offset. Limit operator handles the actual negative LIMIT.
func evalScanLimit(expr expression.Expression, parent value.Value, defval int64, covering bool, context *opContext) int64 {
	limit := evalLimitOffset(expr, parent, defval, covering, context)
	if limit < 0 {
		return defval
	}
	return limit
}

// Negative OFFSET is same as no OFFSET
func evalScanOffset(expr expression.Expression, parent value.Value, covering bool, context *opContext) int64 {
	return max(evalLimitOffset(expr, parent, 0, covering, context), 0)
}

func getKeyspacePath(expr expression.Expression, context *opContext) (*algebra.Path, error) {
	if expr == nil {
		return nil, nil
	}

	v, e := expr.Evaluate(nil, context)
	if e != nil || v == nil || v.Type() != value.STRING {
		return nil, e
	}
	return algebra.NewVariablePathWithContext(v.Actual().(string), context.Namespace(), context.queryContext)
}

func getKeyspace(keyspace datastore.Keyspace, expr expression.Expression, context *opContext) datastore.Keyspace {
	if keyspace == nil {
		path, err := getKeyspacePath(expr, context)
		if err == nil && path != nil {
			keyspace, err = datastore.GetKeyspace(path.Parts()...)
		}
		if err != nil || keyspace == nil {
			context.Error(errors.NewEvaluationError(err, "expr is not valid"))
			return nil
		}
	}
	return keyspace
}

func getQueryVectorIndices(qiVal value.Value) ([]int, errors.Error) {
	qiAct := qiVal.Actual()
	qiArr, ok := qiAct.([]any)
	if !ok {
		return nil, errors.NewInvalidQueryVector("sparse indices not an array")
	}

	queryVectorIndices := make([]int, len(qiArr))
	for i, v := range qiArr {
		var vf int64
		switch val := v.(type) {
		case int:
			vf = int64(val)
		case int64:
			vf = int64(val)
		case int32:
			vf = int64(val)
		case int16:
			vf = int64(val)
		case int8:
			vf = int64(val)
		case uint:
			vf = int64(val)
		case uint64:
			vf = int64(val)
		case uint32:
			vf = int64(val)
		case uint16:
			vf = int64(val)
		case uint8:
			vf = int64(val)
		case uintptr:
			vf = int64(val)
		case float32:
			vf = int64(val)
		case float64:
			vf = int64(val)
		case value.Value:
			if val.Type() != value.NUMBER {
				return nil, errors.NewInvalidQueryVector(fmt.Sprintf("array element (%v) not a number", val))
			}
			n, nok := value.IsIntValue(val)
			if !nok {
				return nil, errors.NewInvalidQueryVector(fmt.Sprintf("array element (%v) not a integer number", val))
			}
			vf = int64(n)
		default:
			return nil, errors.NewInvalidQueryVector(fmt.Sprintf("array element (%v of type %T) not a valid type", val, val))
		}
		if vf < 0 || vf >= math.MaxInt32 {
			return nil, errors.NewInvalidQueryVector(fmt.Sprintf("array element (%v) not a positive int32", vf))
		}

		queryVectorIndices[i] = int(vf)
	}
	return queryVectorIndices, nil
}

func getQueryVectorValue(qvVal value.Value, size int, dense bool) ([]float32, errors.Error) {
	qvAct := qvVal.Actual()
	qvArr, ok := qvAct.([]any)
	if !ok {
		return nil, errors.NewInvalidQueryVector("not an array")
	}

	if len(qvArr) != size {
		var errstr string
		if dense {
			errstr = fmt.Sprintf("number of dimension (%d) does not match index vector dimension (%d)", len(qvArr), size)
		} else {
			errstr = fmt.Sprintf("number of positions (%d) does not match number of values (%d)", size, len(qvArr))
		}
		return nil, errors.NewInvalidQueryVector(errstr)
	}

	queryVector := make([]float32, len(qvArr))
	for i, v := range qvArr {
		var vf float64
		switch val := v.(type) {
		case int:
			vf = float64(val)
		case int64:
			vf = float64(val)
		case int32:
			vf = float64(val)
		case int16:
			vf = float64(val)
		case int8:
			vf = float64(val)
		case uint:
			vf = float64(val)
		case uint64:
			vf = float64(val)
		case uint32:
			vf = float64(val)
		case uint16:
			vf = float64(val)
		case uint8:
			vf = float64(val)
		case uintptr:
			vf = float64(val)
		case float32:
			vf = float64(val)
		case float64:
			vf = val
		case value.Value:
			if val.Type() != value.NUMBER {
				return nil, errors.NewInvalidQueryVector(fmt.Sprintf("array element (%v) not a number", val))
			}
			vf = value.AsNumberValue(val).Float64()
		default:
			return nil, errors.NewInvalidQueryVector(fmt.Sprintf("array element (%v of type %T) not a valid type", val, val))
		}
		if vf < -math.MaxFloat32 || vf > math.MaxFloat32 {
			return nil, errors.NewInvalidQueryVector(fmt.Sprintf("array element (%v) not a float32", vf))
		}

		queryVector[i] = float32(vf)
	}
	return queryVector, nil
}

func getIndexVector(planIndexVector *plan.IndexVector, indexVector *datastore.IndexVector, parent value.Value,
	dimension int, context *opContext) errors.Error {

	val, err := planIndexVector.QueryVector.Evaluate(parent, context)
	if err != nil {
		return errors.NewEvaluationError(err, "index vector parameter: query vector")
	}

	if planIndexVector.VectorType == datastore.IK_SPARSE_VECTOR_NAME {
		if val.Type() != value.ARRAY {
			return errors.NewInvalidQueryVector("not an array")
		}
		_, ok2 := val.Index(2)
		qiVal, ok1 := val.Index(0)
		qvVal, ok := val.Index(1)
		if ok2 || !ok1 || qiVal.Type() != value.ARRAY || !ok || qvVal.Type() != value.ARRAY {
			return errors.NewInvalidQueryVector("not a sparse vector")
		}
		queryIndices, err := getQueryVectorIndices(qiVal)
		if err != nil {
			return err
		}
		queryVector, err := getQueryVectorValue(qvVal, len(queryIndices), false)
		if err != nil {
			return err
		}
		indexVector.QuerySparseVector = &datastore.SparseVector{Indices: queryIndices, Values: queryVector}
	} else if planIndexVector.VectorType == datastore.IK_DENSE_VECTOR_NAME {
		queryVector, err := getQueryVectorValue(val, dimension, true)
		if err != nil {
			return err
		}
		indexVector.QueryVector = queryVector
	}

	if planIndexVector.Probes != nil {
		probesVal, err := planIndexVector.Probes.Evaluate(parent, context)
		if err != nil {
			return errors.NewEvaluationError(err, "index vector parameter: probes")
		}
		probes, ok := value.IsIntValue(probesVal)
		if !ok {
			return errors.NewInvalidProbes("not an integer")
		}
		indexVector.Probes = int(probes)
	}

	if planIndexVector.TopNScan != nil {
		topNScanVal, err := planIndexVector.TopNScan.Evaluate(parent, context)
		if err != nil {
			return errors.NewEvaluationError(err, "index vector parameter: topNScan")
		}
		topNScan, ok := value.IsIntValue(topNScanVal)
		if !ok {
			return errors.NewInvalidTopNScan("not an integer")
		}
		indexVector.TopNScan = int(topNScan)
	}

	if planIndexVector.TopNTerms != nil {
		nnzVal, err := planIndexVector.TopNTerms.Evaluate(parent, context)
		if err != nil {
			return errors.NewEvaluationError(err, "index vector parameter: topNTerms")
		}
		nnz, ok := value.IsIntValue(nnzVal)
		if !ok || nnz < 0 {
			return errors.NewInvalidTopNTerms("not a non-negative integer")
		}
		indexVector.SparseTopNTerms = int(nnz)
	}

	if planIndexVector.ReRank != nil {
		avVal, err := planIndexVector.ReRank.Evaluate(parent, context)
		if err != nil {
			return errors.NewEvaluationError(err, "index vector parameter: rerank")
		}
		if avVal.Type() != value.BOOLEAN {
			return errors.NewInvalidReRank("not a boolean")
		}
		avAct := avVal.Actual().(bool)
		indexVector.ReRank = avAct
	}

	return nil
}

func getIndexPartitionSets(planIndexPartitionSets plan.IndexPartitionSets, parent value.Value,
	context *opContext) (datastore.IndexPartitionSets, errors.Error) {

	indexPartitionSets := make(datastore.IndexPartitionSets, len(planIndexPartitionSets))
	for i, planPartitionSet := range planIndexPartitionSets {
		partitionSet := make(value.Values, len(planPartitionSet.PartitionSet))
		for j, partitionExpr := range planPartitionSet.PartitionSet {
			psVal, err := partitionExpr.Evaluate(parent, context)
			if err != nil {
				return nil, errors.NewEvaluationError(err, "index partition set")
			}
			partitionSet[j] = psVal
		}
		indexPartitionSets[i] = &datastore.IndexPartitionSet{partitionSet}
	}

	return indexPartitionSets, nil
}

var _INDEX_SCAN_POOL = util.NewSlicePool[Operator](16)
var _INDEX_VALUE_POOL = util.NewMapPool[string, value.AnnotatedValue](1024)
var _INDEX_BIT_POOL = util.NewMapPool[string, int64](1024)
