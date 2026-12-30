//  Copyright 2016-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package value

import (
	"fmt"
	"math"
	"math/big"
)

type NumberValue interface {
	Value

	Add(n NumberValue) NumberValue
	IDiv(n NumberValue) Value
	IMod(n NumberValue) Value
	Mult(n NumberValue) NumberValue
	Neg() NumberValue
	Sub(n NumberValue) NumberValue
	Int64() int64
	Float64() float64
}

func AsNumberValue(v Value) NumberValue {
	switch v := v.(type) {
	case NumberValue:
		return v
	case AnnotatedValue:
		return AsNumberValue(v.GetValue())
	default:
		panic(fmt.Sprintf("Invalid NumberValue %v", v))
	}
}

// The integer part of the number. Returns false if it does not fit: the result of such a conversion depends on the processor.
func integerPart(n NumberValue) (int64, bool) {
	if i, ok := n.(intValue); ok {
		return int64(i), true
	}
	f := math.Trunc(n.Float64())
	if IsInt(f) {
		return int64(f), true
	}
	return 0, false
}

// The integer part of any number, nil for NaN and infinity
func bigIntegerPart(n NumberValue) *big.Int {
	if i, ok := integerPart(n); ok {
		return big.NewInt(i)
	}
	f := n.Float64()
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	rv, _ := big.NewFloat(f).Int(nil)
	return rv
}

func bigIntegerValue(i *big.Int) Value {
	if i.IsInt64() {
		return intValue(i.Int64())
	}
	f, _ := new(big.Float).SetInt(i).Float64()
	return floatValue(f)
}

// Divide the integer parts of both numbers. NULL if the integer part of the divisor is 0, e.g. for 0.5
func integerDivide(first, second NumberValue) Value {
	a, ok1 := integerPart(first)
	b, ok2 := integerPart(second)
	if ok1 && ok2 {
		if b == 0 {
			return NULL_VALUE
		} else if b == -1 {
			return intValue(a).Neg() // -2^63 / -1 is not a valid int64
		}
		return intValue(a / b)
	}
	x, y := bigIntegerPart(first), bigIntegerPart(second)
	if x == nil || y == nil || y.Sign() == 0 {
		return NULL_VALUE
	}
	return bigIntegerValue(x.Quo(x, y))
}

// The remainder of integerDivide()
func integerModulo(first, second NumberValue) Value {
	a, ok1 := integerPart(first)
	b, ok2 := integerPart(second)
	if ok1 && ok2 {
		if b == 0 {
			return NULL_VALUE
		}
		return intValue(a % b)
	}
	x, y := bigIntegerPart(first), bigIntegerPart(second)
	if x == nil || y == nil || y.Sign() == 0 {
		return NULL_VALUE
	}
	return bigIntegerValue(x.Rem(x, y))
}
