//  Copyright 2024-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package expression

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"strings"

	"github.com/couchbase/query/errors"
	"github.com/couchbase/query/value"
)

type VectorMetric string

const (
	EUCLIDEAN         VectorMetric = "euclidean"
	EUCLIDEAN_SQUARED VectorMetric = "euclidean_squared"
	L2                VectorMetric = "l2"         // same as euclidean
	L2_SQUARED        VectorMetric = "l2_squared" // same as euclidean_squared
	COSINE            VectorMetric = "cosine"     // 1 - cosine_sim
	DOT               VectorMetric = "dot"        // negate of dot_product
	EMPTY_METRIC      VectorMetric = ""
)

const (
	_DENSE  = "dense"
	_SPARSE = "sparse"
	_MULTI  = "multi"
	_FP32   = "fp32"
	_FP16   = "fp16"
	_BF16   = "bf16"
)

const (
	BASE_SIZE        = 4
	HALF_BASE_SIZE   = 2
	_DEF_SPARSE_SIZE = 128
	_DEF_DENSE_SIZE  = 128
)

func GetVectorMetric(arg string) (metric VectorMetric) {
	switch strings.ToLower(arg) {
	case "euclidean":
		metric = EUCLIDEAN
	case "euclidean_squared":
		metric = EUCLIDEAN_SQUARED
	case "l2":
		metric = L2
	case "l2_squared":
		metric = L2_SQUARED
	case "cosine":
		metric = COSINE
	case "dot":
		metric = DOT
	default:
		metric = EMPTY_METRIC
	}
	return
}

type VectorDistance struct {
	FunctionBase
	metric        VectorMetric
	constQueryVec *QueryVector // only for a constant query vector; not modified once set
}

func NewVectorDistance(operands Expressions) Function {
	var metric VectorMetric
	// get metric (3rd argument)
	// MinArgs()/MaxArgs() ensures len(operands) == 3
	ev := operands[2].Value()
	if ev != nil && ev.Type() == value.STRING {
		metric = GetVectorMetric(ev.ToString())
	}

	rv := &VectorDistance{
		metric: metric,
	}
	rv.Init("vector_distance", operands...)
	rv.expr = rv
	return rv
}

func (this *VectorDistance) Copy() Expression {
	rv := &VectorDistance{
		metric:        this.metric,
		constQueryVec: this.constQueryVec,
	}
	rv.Init(this.name, this.operands.Copy()...)
	rv.expr = rv
	rv.BaseCopy(this)
	return rv
}

func (this *VectorDistance) Accept(visitor Visitor) (any, error) {
	return visitor.VisitFunction(this)
}

func (this *VectorDistance) PropagatesNull() bool { return false }
func (this *VectorDistance) Indexable() bool      { return false }
func (this *VectorDistance) Type() value.Type     { return value.NUMBER }
func (this *VectorDistance) MinArgs() int {
	return 3
}

func (this *VectorDistance) MaxArgs() int {
	return 3
}

func (this *VectorDistance) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewVectorDistance(operands)
	}
}

func (this *VectorDistance) ValidOperands() error {
	field := this.operands[0].Static()
	if field != nil {
		return errors.NewVectorFuncInvalidField(this.name, field.String())
	}
	switch this.metric {
	case EUCLIDEAN, EUCLIDEAN_SQUARED, L2, L2_SQUARED, COSINE, DOT:
		// no-op
	default:
		return errors.NewVectorFuncInvalidMetric(this.name, string(this.metric))
	}
	qVecExpr := this.operands[1]
	qVecVal := qVecExpr.Value()
	if qVecVal != nil {
		queryVec, err := newDenseQueryVector(qVecVal)
		if err != nil {
			return err
		}
		this.constQueryVec = queryVec
	} else if qVecExpr.Static() == nil {
		return errors.NewInvalidQueryVector("query vector must be static (e.g. constant, positional/named parameter or WITH alias)")
	}
	return nil
}

func (this *VectorDistance) Metric() VectorMetric {
	return this.metric
}

func (this *VectorDistance) Field() Expression {
	return this.operands[0]
}

func (this *VectorDistance) QueryVector() Expression {
	return this.operands[1]
}

func (this *VectorDistance) Evaluate(item value.Value, context Context) (value.Value, error) {
	defer this.AddPhaseCount(context, 1)
	return vectorDistance(this, this.metric, this.constQueryVec, item, context)
}

/*
Query vector of a vector distance function in the form used for evaluation.
It may be used by multiple goroutines, thus it must not be modified once built.
*/
type QueryVector struct {
	// dense
	dense      []float64
	sumSquares float64

	// sparse
	indices []int32
	values  []float32
	lookup  map[int32]float32
}

func newDenseQueryVector(vec value.Value) (*QueryVector, error) {
	if valid, errStr := validVector(vec, 0); !valid {
		return nil, errors.NewInvalidQueryVector(errStr)
	}
	rv := &QueryVector{dense: make([]float64, 0, _DEF_DENSE_SIZE)}
	for i := 0; ; i++ {
		v, ok := vec.Index(i)
		if !ok {
			break
		}
		f := value.AsNumberValue(v).Float64()
		rv.dense = append(rv.dense, f)
		rv.sumSquares += f * f
	}
	return rv, nil
}

func newSparseQueryVector(vec value.Value) (*QueryVector, error) {
	valid, indices, values, errStr := validSparseVector(vec)
	if !valid {
		return nil, errors.NewInvalidQueryVector(errStr)
	}
	rv := &QueryVector{
		indices: indices,
		values:  values,
		lookup:  make(map[int32]float32, len(indices)),
	}
	for i, v := range indices {
		rv.lookup[v] = values[i]
	}
	return rv, nil
}

/*
Whether this was built from an equal dense vector. Does not allocate.
*/
func (this *QueryVector) isDense(vec value.Value) bool {
	if vec.Type() != value.ARRAY {
		return false
	}
	for i, f := range this.dense {
		v, ok := vec.Index(i)
		if !ok || v.Type() != value.NUMBER || value.AsNumberValue(v).Float64() != f {
			return false
		}
	}
	_, ok := vec.Index(len(this.dense))
	return !ok
}

/*
Whether this was built from an equal sparse vector. Does not allocate.
*/
func (this *QueryVector) isSparse(vec value.Value) bool {
	if vec.Type() != value.ARRAY {
		return false
	}
	ivec, ok1 := vec.Index(0)
	vvec, ok2 := vec.Index(1)
	_, ok3 := vec.Index(2)
	if !ok1 || !ok2 || ok3 || ivec.Type() != value.ARRAY || vvec.Type() != value.ARRAY {
		return false
	}
	for i, n := range this.indices {
		iv, iOk := ivec.Index(i)
		v, vOk := vvec.Index(i)
		if !iOk || !vOk || iv.Type() != value.NUMBER || v.Type() != value.NUMBER {
			return false
		}
		if in, ok := value.IsIntValue(iv); !ok || in != int64(n) {
			return false
		}
		if float32(value.AsNumberValue(v).Float64()) != this.values[i] {
			return false
		}
	}
	_, ok1 = ivec.Index(len(this.indices))
	_, ok2 = vvec.Index(len(this.indices))
	return !ok1 && !ok2
}

/*
Get the query vector (2nd operand) of a vector distance function.

Note that during execution the expression itself comes from the plan, which may be shared among multiple executions
(prepared statements, parallel operators), thus the expression must not be changed during execution.
The query vector is kept in the execution context instead.
*/
func getQueryVector(expr Function, sparse bool, item value.Value, context Context) (*QueryVector, error) {
	var cached *QueryVector
	vectorContext, ok := context.(QueryVectorContext)
	if ok {
		cached = vectorContext.GetQueryVector(expr)
	}

	// constants and query parameters do not change during an execution
	operand := expr.Operands()[1]
	if cached != nil && operand.StaticNoVariable() != nil {
		return cached, nil
	}

	vec, err := operand.Evaluate(item, context)
	if err != nil {
		return nil, err
	}

	// anything else (e.g. WITH alias, field) may change, but most often it does not
	var queryVec *QueryVector
	if sparse {
		if cached != nil && cached.isSparse(vec) {
			return cached, nil
		}
		queryVec, err = newSparseQueryVector(vec)
	} else {
		if cached != nil && cached.isDense(vec) {
			return cached, nil
		}
		queryVec, err = newDenseQueryVector(vec)
	}
	if err != nil {
		return nil, err
	}
	if ok {
		vectorContext.CacheQueryVector(expr, queryVec)
	}
	return queryVec, nil
}

func vectorDistance(expr Function, metric VectorMetric, queryVec *QueryVector, item value.Value, context Context) (
	value.Value, error) {

	vec, err := expr.Operands()[0].Evaluate(item, context)
	if err != nil {
		return nil, err
	}
	if vec.Type() == value.MISSING {
		return value.MISSING_VALUE, nil
	} else if vec.Type() != value.ARRAY {
		return value.NULL_VALUE, nil
	}
	if queryVec == nil {
		queryVec, err = getQueryVector(expr, false, item, context)
		if err != nil {
			return nil, err
		}
	}

	var dist, sdf float64
	for i, qf := range queryVec.dense {
		dv, ok := vec.Index(i)
		if !ok || dv.Type() != value.NUMBER {
			return value.NULL_VALUE, nil
		}
		df := value.AsNumberValue(dv).Float64()
		if df < -math.MaxFloat32 || df > math.MaxFloat32 {
			return value.NULL_VALUE, nil
		}
		switch metric {
		case EUCLIDEAN, L2, EUCLIDEAN_SQUARED, L2_SQUARED:
			dist += (df - qf) * (df - qf)
		case DOT:
			dist += df * qf
		case COSINE:
			dist += df * qf
			sdf += df * df
		}
	}
	if _, ok := vec.Index(len(queryVec.dense)); ok {
		// different dimensions
		return value.NULL_VALUE, nil
	}
	switch metric {
	case EUCLIDEAN, L2:
		return value.NewValue(math.Sqrt(dist)), nil
	case EUCLIDEAN_SQUARED, L2_SQUARED:
		return value.NewValue(dist), nil
	case DOT:
		return value.NewValue(-dist), nil
	case COSINE:
		if sdf == float64(0) || queryVec.sumSquares == float64(0) {
			return value.NULL_VALUE, nil
		}
		return value.NewValue(1.0 - (dist / (math.Sqrt(sdf) * math.Sqrt(queryVec.sumSquares)))), nil
	}
	return value.NULL_VALUE, nil
}

func vectorSparseDistance(operands Expressions, item value.Value, querySparseMap map[int32]float32,
	context Context) (value.Value, error) {

	vec, err := operands[0].Evaluate(item, context)
	if err != nil {
		return nil, err
	}
	if vec.Type() == value.MISSING {
		return value.MISSING_VALUE, nil
	} else if vec.Type() != value.ARRAY {
		return value.NULL_VALUE, nil
	}

	var ok bool
	_, ok2 := vec.Index(2)
	ivec, ok1 := vec.Index(0)
	vec, ok = vec.Index(1)
	if ok2 || !ok1 || ivec.Type() != value.ARRAY || !ok || vec.Type() != value.ARRAY {
		return value.NULL_VALUE, nil
	}

	var dist float64
	for i := 0; ; i++ {
		iv, iOk := ivec.Index(i)
		dv, dOk := vec.Index(i)
		if !iOk && !dOk {
			break
		} else if iOk && dOk {
			if iv.Type() != value.NUMBER || dv.Type() != value.NUMBER {
				return value.NULL_VALUE, nil
			}
			in, nok := value.IsIntValue(iv)
			df := value.AsNumberValue(dv).Float64()
			if !nok || in < 0 || in >= math.MaxInt32 ||
				df < -math.MaxFloat32 || df > math.MaxFloat32 {
				return value.NULL_VALUE, nil
			}
			if qf, qfOk := querySparseMap[int32(in)]; qfOk {
				dist += df * float64(qf)
			}
		} else {
			return value.NULL_VALUE, nil
		}
	}
	return value.NewValue(-dist), nil
}

type ApproxVectorDistance struct {
	FunctionBase
	metric        VectorMetric
	constQueryVec *QueryVector // only for a constant query vector; not modified once set
}

func NewApproxVectorDistance(operands Expressions) Function {
	var metric VectorMetric
	// get metric (3rd argument)
	// MinArgs() ensures len(operands) >= 3
	if ev := operands[2].Value(); ev != nil {
		if ev.Type() == value.STRING {
			metric = GetVectorMetric(ev.ToString())
		}
	}

	rv := &ApproxVectorDistance{
		metric: metric,
	}
	rv.Init("approx_vector_distance", operands...)
	rv.expr = rv
	return rv
}

func (this *ApproxVectorDistance) Copy() Expression {
	rv := &ApproxVectorDistance{
		metric:        this.metric,
		constQueryVec: this.constQueryVec,
	}
	rv.Init(this.name, this.operands.Copy()...)
	rv.expr = rv
	rv.BaseCopy(this)
	return rv
}

func (this *ApproxVectorDistance) Accept(visitor Visitor) (any, error) {
	return visitor.VisitFunction(this)
}

func (this *ApproxVectorDistance) PropagatesNull() bool { return false }
func (this *ApproxVectorDistance) Indexable() bool      { return false }
func (this *ApproxVectorDistance) Type() value.Type     { return value.NUMBER }
func (this *ApproxVectorDistance) MinArgs() int {
	return 3
}

func (this *ApproxVectorDistance) MaxArgs() int {
	return 6
}

func (this *ApproxVectorDistance) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewApproxVectorDistance(operands)
	}
}

func (this *ApproxVectorDistance) ValidOperands() error {
	field := this.operands[0].Static()
	if field != nil {
		return errors.NewVectorFuncInvalidField(this.name, field.String())
	}
	switch this.metric {
	case EUCLIDEAN, EUCLIDEAN_SQUARED, L2, L2_SQUARED, COSINE, DOT:
		// no-op
	default:
		return errors.NewVectorFuncInvalidMetric(this.name, string(this.metric))
	}
	qVecExpr := this.operands[1]
	qVecVal := qVecExpr.Value()
	if qVecVal != nil {
		queryVec, err := newDenseQueryVector(qVecVal)
		if err != nil {
			return err
		}
		this.constQueryVec = queryVec
	} else if qVecExpr.Static() == nil {
		return errors.NewInvalidQueryVector("query vector must be static (e.g. constant, positional/named parameter or WITH alias)")
	}
	return nil
}

func (this *ApproxVectorDistance) Metric() VectorMetric {
	return this.metric
}

func (this *ApproxVectorDistance) Field() Expression {
	return this.operands[0]
}

func (this *ApproxVectorDistance) QueryVector() Expression {
	return this.operands[1]
}

func (this *ApproxVectorDistance) Nprobes() Expression {
	if len(this.operands) > 3 {
		return this.operands[3]
	}
	return nil
}

func (this *ApproxVectorDistance) ReRank() Expression {
	if len(this.operands) > 4 {
		return this.operands[4]
	}
	return nil
}

func (this *ApproxVectorDistance) HasReRank(useVar bool) bool {
	if len(this.operands) > 4 {
		rerankExpr := this.operands[4]
		if rerankExpr != nil {
			rerankVal := rerankExpr.Value()
			// if the value is unknown, the caller decides whether to treat it as true or false
			if rerankVal == nil {
				return useVar
			} else if rerankVal.Type() == value.BOOLEAN && rerankVal.Truth() {
				return true
			}
		}
	}
	return false
}

func (this *ApproxVectorDistance) TopNScan() Expression {
	if len(this.operands) > 5 {
		return this.operands[5]
	}
	return nil
}

func (this *ApproxVectorDistance) NeedSquareRoot() bool {
	return this.metric == EUCLIDEAN || this.metric == L2
}

func (this *ApproxVectorDistance) Evaluate(item value.Value, context Context) (value.Value, error) {
	defer this.AddPhaseCount(context, 1)
	return vectorDistance(this, this.metric, this.constQueryVec, item, context)
}

type SparseVectorDistance struct {
	FunctionBase
	constQueryVec *QueryVector // only for a constant query vector; not modified once set
}

func NewSparseVectorDistance(operands Expressions) Function {
	rv := &SparseVectorDistance{}
	rv.Init("sparse_vector_distance", operands...)
	rv.expr = rv
	return rv
}

func (this *SparseVectorDistance) Copy() Expression {
	rv := &SparseVectorDistance{
		constQueryVec: this.constQueryVec,
	}
	rv.Init(this.name, this.operands.Copy()...)
	rv.expr = rv
	rv.BaseCopy(this)
	return rv
}

func (this *SparseVectorDistance) Accept(visitor Visitor) (any, error) {
	return visitor.VisitFunction(this)
}

func (this *SparseVectorDistance) PropagatesNull() bool { return false }
func (this *SparseVectorDistance) Indexable() bool      { return false }
func (this *SparseVectorDistance) Type() value.Type     { return value.NUMBER }
func (this *SparseVectorDistance) MinArgs() int {
	return 2
}

func (this *SparseVectorDistance) MaxArgs() int {
	return 5
}

func (this *SparseVectorDistance) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewSparseVectorDistance(operands)
	}
}

func (this *SparseVectorDistance) ValidOperands() error {
	field := this.operands[0].Static()
	if field != nil {
		return errors.NewVectorFuncInvalidField(this.name, field.String())
	}
	qVec := this.operands[1].Value()
	if qVec != nil {
		queryVec, err := newSparseQueryVector(qVec)
		if err != nil {
			return err
		}
		this.constQueryVec = queryVec
	}
	return nil
}

func (this *SparseVectorDistance) Field() Expression {
	return this.operands[0]
}

func (this *SparseVectorDistance) QueryVector() Expression {
	return this.operands[1]
}

func (this *SparseVectorDistance) Nprobes() Expression {
	if len(this.operands) > 2 {
		return this.operands[2]
	}
	return nil
}

func (this *SparseVectorDistance) TopNScan() Expression {
	if len(this.operands) > 3 {
		return this.operands[3]
	}
	return nil
}

func (this *SparseVectorDistance) TopNTerms() Expression {
	if len(this.operands) > 4 {
		return this.operands[4]
	}
	return nil
}

func (this *SparseVectorDistance) Evaluate(item value.Value, context Context) (value.Value, error) {
	defer this.AddPhaseCount(context, 1)
	queryVec := this.constQueryVec
	if queryVec == nil {
		var err error
		queryVec, err = getQueryVector(this, true, item, context)
		if err != nil {
			return nil, err
		}
	}
	return vectorSparseDistance(this.operands, item, queryVec.lookup, context)
}

type IsVector struct {
	FunctionBase
	dimension int
}

func NewIsVector(operands Expressions) Function {
	rv := &IsVector{}
	rv.Init("isvector", operands...)
	rv.expr = rv
	return rv
}

func (this *IsVector) Copy() Expression {
	rv := &IsVector{}
	rv.Init(this.name, this.operands.Copy()...)
	rv.expr = rv
	rv.BaseCopy(this)
	return rv
}

func (this *IsVector) Accept(visitor Visitor) (any, error) {
	return visitor.VisitFunction(this)
}

/*
The 3rd argument (vector type, e.g. 'float32') is case-insensitive, so
isvector(v, 128, 'FLOAT32') and isvector(v, 128, 'float32') are equivalent.
*/
func (this *IsVector) EquivalentTo(other Expression) bool {
	if this.FunctionBase.EquivalentTo(other) {
		return true
	}
	that, ok := other.(*IsVector)
	if !ok || len(this.operands) != len(that.operands) || len(this.operands) != this.MinArgs() {
		return false
	}
	return this.operands[0].EquivalentTo(that.operands[0]) &&
		this.operands[1].EquivalentTo(that.operands[1]) &&
		(this.operands[2].EquivalentTo(that.operands[2]) ||
			constEqualIgnoreCase(this.operands[2].Value(), that.operands[2].Value()))
}

func (this *IsVector) Type() value.Type { return value.BOOLEAN }

/*
The result for MISSING and NULL is FALSE.
*/
func (this *IsVector) PropagatesMissing() bool { return false }

func (this *IsVector) PropagatesNull() bool { return false }

func (this *IsVector) MinArgs() int {
	return 3
}

func (this *IsVector) MaxArgs() int {
	return this.MinArgs()
}

func (this *IsVector) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewIsVector(operands)
	}
}

func (this *IsVector) getDimension(ev value.Value) (int, error) {
	if ev.Type() == value.NUMBER {
		if n, nok := value.IsIntValue(ev); nok && n > 0 {
			return int(n), nil
		}
	}
	return 0, errors.NewIsVectorInvalidDimension(ev.ToString())
}

func (this *IsVector) ValidOperands() (err error) {
	ev := this.operands[1].Value()
	if ev != nil {
		this.dimension, err = this.getDimension(ev)
		if err != nil {
			return err
		}
	} else if esv := this.operands[1].Static(); esv == nil {
		return errors.NewIsVectorInvalidArg("2nd argument must be constant or positional/named parameter")
	}
	ev = this.operands[2].Value()
	if ev == nil || ev.Type() != value.STRING || strings.ToLower(ev.ToString()) != "float32" {
		return errors.NewIsVectorInvalidArg("3rd argument must be 'float32'")
	}
	return nil
}

func (this *IsVector) Evaluate(item value.Value, context Context) (value.Value, error) {
	vec, err := this.operands[0].Evaluate(item, context)
	if err != nil {
		return nil, err
	}
	if vec.Type() != value.ARRAY {
		return value.FALSE_VALUE, nil
	}
	// do not save the dimension in the expression, which may be shared among multiple executions
	dimension := this.dimension
	if dimension <= 0 {
		var dv value.Value
		dv, err = this.operands[1].Evaluate(item, context)
		if err != nil {
			return nil, err
		}
		dimension, err = this.getDimension(dv)
		if err != nil {
			return nil, err
		}
	}
	if valid, _ := validVector(vec, dimension); valid {
		return value.TRUE_VALUE, nil
	}
	return value.FALSE_VALUE, nil
}

func validVector(vec value.Value, dimension int) (bool, string) {
	if vec == nil {
		return false, "nil value used for vector"
	} else if vec.Type() != value.ARRAY {
		return false, "not an array"
	}
	for i := 0; ; i++ {
		v, ok := vec.Index(i)
		if !ok {
			if dimension > 0 {
				if i == dimension {
					return true, ""
				} else {
					return false, fmt.Sprintf("number of dimension (%d) does not match dimension specified (%d)", i, dimension)
				}
			}
			break
		} else if dimension > 0 && i >= dimension {
			return false, fmt.Sprintf("number of dimension (%d) does not match dimension specified (%d)", i, dimension)
		} else {
			if v.Type() != value.NUMBER {
				return false, fmt.Sprintf("array element (%v) not a number", v)
			}
			vf := value.AsNumberValue(v).Float64()
			if vf < -math.MaxFloat32 || vf > math.MaxFloat32 {
				return false, fmt.Sprintf("array element (%v) not a float32", vf)
			}
		}
	}
	return true, ""
}

func validSparseVector(vec value.Value) (bool, []int32, []float32, string) {
	if vec == nil {
		return false, nil, nil, "nil value used for vector"
	} else if vec.Type() != value.ARRAY {
		return false, nil, nil, "not an array"
	}
	var ok bool
	_, ok2 := vec.Index(2)
	ivec, ok1 := vec.Index(0)
	vec, ok = vec.Index(1)
	if ok2 || !ok1 || ivec.Type() != value.ARRAY || !ok || vec.Type() != value.ARRAY {
		return false, nil, nil, "not a sparse vector"
	}
	var nIndices, nValues int
	rvi := make([]int32, 0, _DEF_SPARSE_SIZE)
	for i := 0; ; i++ {
		v, ok := ivec.Index(i)
		if !ok {
			nIndices = i
			break
		} else {
			if v.Type() != value.NUMBER {
				return false, nil, nil, fmt.Sprintf("indices array contains non-integer(%s)", v.Type().String())
			}
			n, nok := value.IsIntValue(v)
			if !nok || n < 0 || n >= math.MaxInt32 {
				return false, nil, nil, "indices array integer out of range"
			}
			rvi = append(rvi, int32(n))
		}
	}
	rv := make([]float32, 0, len(rvi))
	for i := 0; ; i++ {
		v, ok := vec.Index(i)
		if !ok {
			nValues = i
			break
		} else {
			if v.Type() != value.NUMBER {
				return false, nil, nil, fmt.Sprintf("vaule array element (%v) not a number", v)
			}
			vf := value.AsNumberValue(v).Float64()
			if vf < -math.MaxFloat32 || vf > math.MaxFloat32 {
				return false, nil, nil, fmt.Sprintf("array element (%v) not a float32", vf)
			}
			rv = append(rv, float32(vf))
		}
	}
	if nIndices != nValues {
		return false, nil, nil, "number of indices doesn't match with number of values"
	}
	return true, rvi, rv, ""
}

type DecodeVector struct {
	FunctionBase
}

func NewDecodeVector(operands ...Expression) Function {
	rv := &DecodeVector{}
	rv.Init("decode_vector", operands...)

	rv.expr = rv
	return rv
}

func (this *DecodeVector) Accept(visitor Visitor) (any, error) {
	return visitor.VisitFunction(this)
}

/*
Two DECODE_VECTOR() calls are equivalent if they only differ in optional
arguments that are omitted in one and given their default value in the other
(e.g. decode_vector(s) and decode_vector(s, false)).
*/
func (this *DecodeVector) EquivalentTo(other Expression) bool {
	if this.FunctionBase.EquivalentTo(other) {
		return true
	}
	that, ok := other.(*DecodeVector)
	return ok && vectorFuncEquivalent(this, that, _DECODE_VECTOR_DEFAULTS)
}

func (this *DecodeVector) Type() value.Type { return value.ARRAY }
func (this *DecodeVector) MinArgs() int     { return 1 }
func (this *DecodeVector) MaxArgs() int     { return 4 }

func (this *DecodeVector) Evaluate(item value.Value, context Context) (value.Value, error) {
	var decodeStr string
	var byteOrder binary.ByteOrder
	byteOrder = binary.LittleEndian
	null := false
	missing := false
	vType := _DENSE
	dType := _FP32

	for i, op := range this.operands {
		arg, err := op.Evaluate(item, context)
		if err != nil {
			return nil, err
		} else if arg.Type() == value.MISSING {
			missing = true
		} else if arg.Type() == value.NULL {
			null = true
		} else if !null && !missing {
			if i == 0 {
				if arg.Type() != value.STRING {
					null = true
				} else {
					decodeStr = arg.ToString()
				}
			} else if i == 1 {
				if arg.Type() != value.BOOLEAN {
					null = true
				} else if arg.Truth() {
					byteOrder = binary.BigEndian
				}
			} else if i == 2 {
				if arg.Type() != value.STRING {
					null = true
				} else {
					s := strings.ToLower(arg.ToString())
					if s == _DENSE || s == _SPARSE {
						vType = s
					} else {
						null = true
					}
				}
			} else {
				if arg.Type() != value.STRING {
					null = true
				} else {
					s := strings.ToLower(arg.ToString())
					if s != _FP32 && s != _FP16 && s != _BF16 {
						null = true
					} else {
						dType = s
					}
				}
			}
		}
	}

	if missing {
		return value.MISSING_VALUE, nil
	} else if null {
		return value.NULL_VALUE, nil
	}

	// decode base64 string into []byte (byte array)
	decodedString, err := base64.StdEncoding.DecodeString(decodeStr)
	var decodedVector []any

	entry, read := BASE_SIZE, func(b []byte) float32 { return math.Float32frombits(byteOrder.Uint32(b)) }
	switch dType {
	case _FP16:
		entry, read = HALF_BASE_SIZE, func(b []byte) float32 { return FP16ToFP32(byteOrder.Uint16(b)) }
	case _BF16:
		entry, read = HALF_BASE_SIZE, func(b []byte) float32 { return BF16ToFP32(byteOrder.Uint16(b)) }
	}

	if vType == _SPARSE {
		entry += 4 // uint32 index
	}
	if err != nil || len(decodedString)%entry != 0 {
		return value.NULL_VALUE, nil
	}
	n := len(decodedString) / entry
	// dense: n × read(); sparse: n × Uint32 indices, then n × read() starting at offset 4n

	switch vType {
	case _DENSE:
		decodedVector = make([]any, n)
		offset := 0
		for i := range n {
			decodedVector[i] = read(decodedString[offset : offset+entry])
			offset += entry
		}

	case _SPARSE:
		// n entries: n 4-byte indices, then n values of (entry - 4) bytes.
		valueSize := entry - 4
		indicesVector := make([]any, n)
		valueVector := make([]any, n)
		offset := 0
		for i := range n {
			indicesVector[i] = byteOrder.Uint32(decodedString[offset : offset+4])
			offset += 4
		}
		for i := range n {
			valueVector[i] = read(decodedString[offset : offset+valueSize])
			offset += valueSize
		}
		decodedVector = append(decodedVector, value.NewValue(indicesVector))
		decodedVector = append(decodedVector, value.NewValue(valueVector))
	}
	return value.NewValue(decodedVector), nil
}

func (this *DecodeVector) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewDecodeVector(operands...)
	}
}

type EncodeVector struct {
	FunctionBase
}

func NewEncodeVector(operands ...Expression) Function {
	rv := &EncodeVector{}
	rv.Init("encode_vector", operands...)

	rv.expr = rv
	return rv
}

func (this *EncodeVector) Accept(visitor Visitor) (any, error) {
	return visitor.VisitFunction(this)
}

/*
Two ENCODE_VECTOR() calls are equivalent if they only differ in optional
arguments that are omitted in one and given their default value in the other
(e.g. encode_vector(v) and encode_vector(v, false)).
*/
func (this *EncodeVector) EquivalentTo(other Expression) bool {
	if this.FunctionBase.EquivalentTo(other) {
		return true
	}
	that, ok := other.(*EncodeVector)
	return ok && vectorFuncEquivalent(this, that, _ENCODE_VECTOR_DEFAULTS)
}

func (this *EncodeVector) Type() value.Type { return value.STRING }
func (this *EncodeVector) MinArgs() int     { return 1 }
func (this *EncodeVector) MaxArgs() int     { return 4 }

func (this *EncodeVector) Evaluate(item value.Value, context Context) (value.Value, error) {
	var vec value.Value
	var byteOrder binary.ByteOrder
	byteOrder = binary.LittleEndian
	null := false
	missing := false
	vType := _DENSE
	dType := _FP32

	for i, op := range this.operands {
		arg, err := op.Evaluate(item, context)
		if err != nil {
			return nil, err
		} else if arg.Type() == value.MISSING {
			missing = true
		} else if arg.Type() == value.NULL {
			null = true
		} else if !null && !missing {
			if i == 0 {
				if arg.Type() != value.ARRAY {
					null = true
				} else {
					vec = arg
				}
			} else if i == 1 {
				if arg.Type() != value.BOOLEAN {
					null = true
				} else if arg.Truth() {
					byteOrder = binary.BigEndian
				}
			} else if i == 2 {
				if arg.Type() != value.STRING {
					null = true
				} else {
					s := strings.ToLower(arg.ToString())
					if s == _DENSE || s == _SPARSE {
						vType = s
					} else {
						null = true
					}
				}
			} else {
				if arg.Type() != value.STRING {
					null = true
				} else {
					s := strings.ToLower(arg.ToString())
					if s != _FP32 && s != _FP16 && s != _BF16 {
						null = true
					} else {
						dType = s
					}
				}
			}
		}
	}

	if missing {
		return value.MISSING_VALUE, nil
	} else if null {
		return value.NULL_VALUE, nil
	}

	buf := new(bytes.Buffer)

	if vType == _SPARSE {
		var ok bool
		_, ok2 := vec.Index(2)    // check if there's third array, if it is, return null
		ivec, ok1 := vec.Index(0) // indices vector
		vec, ok = vec.Index(1)    // value vector
		if ok2 || !ok1 || ivec.Type() != value.ARRAY || !ok || vec.Type() != value.ARRAY {
			return value.NULL_VALUE, nil
		}
		for i := 0; ; i++ {
			v, ok := ivec.Index(i)
			if !ok {
				break
			} else {
				if v.Type() != value.NUMBER {
					return value.NULL_VALUE, nil
				}
				n, nok := value.IsIntValue(v)
				if !nok || n < 0 || n >= math.MaxInt32 {
					return value.NULL_VALUE, nil
				}
				if err := binary.Write(buf, byteOrder, int32(n)); err != nil {
					return value.NULL_VALUE, nil
				}
			}
		}
	}

	switch dType {
	case _FP32:
		for i := 0; ; i++ {
			v, ok := vec.Index(i)
			if !ok {
				break
			} else {
				if v.Type() != value.NUMBER {
					return value.NULL_VALUE, nil
				}
				f := value.AsNumberValue(v).Float64()
				if f < -math.MaxFloat32 || f > math.MaxFloat32 {
					return value.NULL_VALUE, nil
				}
				// Convert each float64 to float32 since we're working with 32-bit floating points.
				if err := binary.Write(buf, byteOrder, float32(f)); err != nil {
					return value.NULL_VALUE, nil
				}
			}
		}
	case _FP16, _BF16:
		for i := 0; ; i++ {
			v, ok := vec.Index(i)
			if !ok {
				break
			} else {
				if v.Type() != value.NUMBER {
					return value.NULL_VALUE, nil
				}
				f := value.AsNumberValue(v).Float64()

				var newVal uint16

				if dType == _FP16 {
					newVal, ok = FP64ToFP16(f)
				} else {
					newVal, ok = FP64ToBF16(f)
				}

				if !ok {
					return value.NULL_VALUE, nil
				}

				if err := binary.Write(buf, byteOrder, newVal); err != nil {
					return value.NULL_VALUE, nil
				}
			}
		}
	}

	// Encode the byte slice to Base64.
	str := base64.StdEncoding.EncodeToString(buf.Bytes())
	return value.NewValue(str), nil
}

func (this *EncodeVector) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewEncodeVector(operands...)
	}
}

type NormalizeVector struct {
	UnaryFunctionBase
}

func NewNormalizeVector(operands Expression) Function {
	rv := &NormalizeVector{}
	rv.Init("normalize_vector", operands)

	rv.expr = rv
	return rv
}

func (this *NormalizeVector) Accept(visitor Visitor) (any, error) {
	return visitor.VisitFunction(this)
}

func (this *NormalizeVector) Type() value.Type { return value.ARRAY }
func (this *NormalizeVector) Indexable() bool  { return false }

func (this *NormalizeVector) Evaluate(item value.Value, context Context) (value.Value, error) {
	vec, err := this.operands[0].Evaluate(item, context)
	if err != nil {
		return nil, err
	} else if vec.Type() == value.MISSING {
		return value.MISSING_VALUE, nil
	} else if vec.Type() != value.ARRAY {
		return value.NULL_VALUE, nil
	}
	fvec := make([]any, 0, 32)
	var svf float64
	for i := 0; ; i++ {
		vv, vOk := vec.Index(i)
		if !vOk {
			break
		}
		if vv.Type() != value.NUMBER {
			return value.NULL_VALUE, nil
		}
		vf := value.AsNumberValue(vv).Float64()
		if vf < -math.MaxFloat32 || vf > math.MaxFloat32 {
			return value.NULL_VALUE, nil
		}
		fvec = append(fvec, vf)
		svf += vf * vf
	}
	svf = math.Sqrt(svf)
	if svf == float64(0) {
		return value.NULL_VALUE, nil
	}

	for i, vf := range fvec {
		fvec[i] = vf.(float64) / svf
	}
	return value.NewValue(fvec), nil
}

func (this *NormalizeVector) Constructor() FunctionConstructor {
	return func(operands ...Expression) Function {
		return NewNormalizeVector(operands[0])
	}
}

/*
Default values of the operands of vector functions that take optional
arguments, used when comparing for equivalence. A nil entry means the operand
is required (no default).
Operands: (str/vec, isBigEndian = false, vector type = "dense",
element type = "fp32").
*/
var _DECODE_VECTOR_DEFAULTS = value.Values{nil, value.FALSE_VALUE, value.NewValue(_DENSE), value.NewValue(_FP32)}
var _ENCODE_VECTOR_DEFAULTS = value.Values{nil, value.FALSE_VALUE, value.NewValue(_DENSE), value.NewValue(_FP32)}

/*
Compare two calls of the same vector function (this and that are of the same
type), treating an omitted optional operand as its default value. An optional
operand only matches a default (or a different but equal operand) when it is
a constant; constant strings in optional positions are compared
case-insensitively. Required operands must be equivalent.
*/
func vectorFuncEquivalent(this, that Function, defaults value.Values) bool {
	ours, theirs := this.Operands(), that.Operands()
	n := max(len(theirs), len(ours))

	for i := range n {
		var a, b Expression
		if i < len(ours) {
			a = ours[i]
		}
		if i < len(theirs) {
			b = theirs[i]
		}

		required := i < this.MinArgs()
		if a != nil && b != nil {
			if a.EquivalentTo(b) {
				continue
			}
			if required || !constEqualIgnoreCase(a.Value(), b.Value()) {
				return false
			}
		} else if !required && i < len(defaults) && defaults[i] != nil {
			e := a
			if e == nil {
				e = b
			}
			if e == nil || !constEqualIgnoreCase(e.Value(), defaults[i]) {
				return false
			}
		} else {
			return false
		}
	}

	return true
}

func constEqualIgnoreCase(a, b value.Value) bool {
	// non-constant operand never matches
	if a == nil || b == nil {
		return false
	}
	if a.Type() == value.STRING && b.Type() == value.STRING {
		return strings.EqualFold(a.ToString(), b.ToString())
	}
	return a.Equals(b).Truth()
}
