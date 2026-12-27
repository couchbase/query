//  Copyright 2014-Present Couchbase, Inc.
//
//  Use of this software is governed by the Business Source License included
//  in the file licenses/BSL-Couchbase.txt.  As of the Change Date specified
//  in that file, in accordance with the Business Source License, use of this
//  software will be governed by the Apache License, Version 2.0, included in
//  the file licenses/APL2.txt.

package value

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"strconv"

	"github.com/couchbase/query/util"
)

type intValue int64

var ZERO_NUMBER NumberValue = intValue(0)
var ONE_NUMBER NumberValue = intValue(1)
var NEG_ONE_NUMBER NumberValue = intValue(-1)

var ZERO_VALUE Value = ZERO_NUMBER
var ONE_VALUE Value = ONE_NUMBER
var NEG_ONE_VALUE Value = NEG_ONE_NUMBER

func (this intValue) String() string {
	return strconv.FormatInt(int64(this), 10)
}

func (this intValue) ToString() string {
	return this.String()
}

func (this intValue) MarshalJSON() ([]byte, error) {
	return this.appendJSON(nil), nil
}

/*
Append the MarshalJSON() encoding of the value to b.
*/
func (this intValue) appendJSON(b []byte) []byte {
	return strconv.AppendInt(b, int64(this), 10)
}

/*
Write the MarshalJSON() encoding of the value into the buffer's spare
capacity.
*/
func (this intValue) writeJSON(buf *bytes.Buffer) {
	// room for any int64 and most floats, so that appending does not
	// allocate a slice of its own
	if buf.Available() < _NUMBER_JSON_SIZE {
		buf.Grow(_NUMBER_JSON_SIZE)
	}
	buf.Write(this.appendJSON(buf.AvailableBuffer()))
}

// space reserved in a buffer before a number is appended to it
const _NUMBER_JSON_SIZE = 32

func (this intValue) WriteXML(order []string, w io.Writer, prefix string, indent string, fast bool) error {
	var err error
	if prefix != "" {
		_, err = w.Write([]byte(getFullPrefix(prefix, "")))
		if err != nil {
			return err
		}
	}
	_, err = w.Write([]byte(fmt.Sprintf("<int>%d</int>", int64(this))))
	return err
}

func (this intValue) WriteJSON(order []string, w io.Writer, prefix, indent string, fast bool) error {
	if buf, ok := w.(*bytes.Buffer); ok {
		this.writeJSON(buf)
		return nil
	}
	_, err := w.Write(this.appendJSON(nil))
	return err
}

func (this intValue) WriteSpill(w io.Writer, buf []byte) error {
	b := []byte{_SPILL_TYPE_VALUE}
	_, err := w.Write(b)
	if err == nil {
		err = writeSpillValue(w, int64(this), buf)
	}
	return err
}

func (this intValue) ReadSpill(trackMem func(int64) error, r io.Reader, buf []byte) error {
	v, err := readSpillValue(trackMem, r, buf)
	if err == nil && v != nil {
		this = intValue(v.(int64))
	} else {
		this = intValue(0)
	}
	return err
}

/*
Type NUMBER
*/
func (this intValue) Type() Type {
	return NUMBER
}

/*
Cast receiver to float64. We cannot use int64 unless all Expressions
can handle both float64 and int64.
*/
func (this intValue) Actual() any {
	return float64(this)
}

/*
Return int64 and avoid any lossiness due to rounding / representation.
*/
func (this intValue) ActualForIndex() any {
	return int64(this)
}

func (this intValue) Equals(other Value) Value {
	other = unwrapValue(other)
	switch other := other.(type) {
	case missingValue:
		return other
	case *nullValue:
		return other
	case intValue:
		if this == other {
			return TRUE_VALUE
		}
	case floatValue:
		if float64(this) == float64(other) {
			return TRUE_VALUE
		}
	}

	return FALSE_VALUE
}

func (this intValue) EquivalentTo(other Value) bool {
	other = unwrapValue(other)
	switch other := other.(type) {
	case intValue:
		return this == other
	case floatValue:
		return float64(this) == float64(other)
	default:
		return false
	}
}

func (this intValue) Collate(other Value) int {
	other = unwrapValue(other)
	switch other := other.(type) {
	case intValue:
		switch {
		case this < other:
			return -1
		case this > other:
			return 1
		default:
			return 0
		}
	case floatValue:
		return collateFloat(float64(this), float64(other))
	default:
		return int(NUMBER - other.Type())
	}

}

func (this intValue) Compare(other Value) Value {
	other = unwrapValue(other)
	switch other := other.(type) {
	case missingValue:
		return other
	case *nullValue:
		return other
	default:
		return intValue(this.Collate(other))
	}
}

/*
Returns true in the event the receiver is not 0 and it isn’t
a NaN value
*/
func (this intValue) Truth() bool {
	return this != 0
}

/*
Return receiver
*/
func (this intValue) Copy() Value {
	return this
}

/*
Return receiver
*/
func (this intValue) CopyForUpdate() Value {
	return this
}

/*
Calls missingField.
*/
func (this intValue) Field(field string) (Value, bool) {
	return missingField(field), false
}

/*
Not valid for NUMBER.
*/
func (this intValue) SetField(field string, val any) error {
	return Unsettable(field)
}

/*
Not valid for NUMBER.
*/
func (this intValue) UnsetField(field string) error {
	return Unsettable(field)
}

/*
Calls missingIndex.
*/
func (this intValue) Index(index int) (Value, bool) {
	return missingIndex(index), false
}

/*
Not valid for NUMBER.
*/
func (this intValue) SetIndex(index int, val any) error {
	return Unsettable(strconv.Itoa(index))
}

/*
Returns NULL_VALUE
*/
func (this intValue) Slice(start, end int) (Value, bool) {
	return NULL_VALUE, false
}

/*
Returns NULL_VALUE
*/
func (this intValue) SliceTail(start int) (Value, bool) {
	return NULL_VALUE, false
}

/*
Returns NULL_VALUE
*/
func (this intValue) Append(elems []any) (Value, bool) {
	return NULL_VALUE, false
}

/*
Returns the input buffer as is.
*/
func (this intValue) Descendants(buffer []any) []any {
	return buffer
}

/*
As number has no fields, return nil.
*/
func (this intValue) Fields() map[string]any {
	return nil
}

func (this intValue) FieldNames(buffer []string) []string {
	return nil
}

/*
Returns the input buffer as is.
*/
func (this intValue) DescendantPairs(buffer []util.IPair) []util.IPair {
	return buffer
}

/*
NUMBER is succeeded by STRING.
*/
func (this intValue) Successor() Value {
	if this < math.MaxInt64 {
		return intValue(this + 1)
	} else {
		return EMPTY_STRING_VALUE
	}
}

func (this intValue) Track() {
}

func (this intValue) Recycle() {
}

func (this intValue) Tokens(set *Set, options Value) *Set {
	set.Add(this)
	return set
}

func (this intValue) ContainsToken(token, options Value) bool {
	return this.EquivalentTo(token)
}

func (this intValue) ContainsMatchingToken(matcher MatchFunc, options Value) bool {
	return matcher(int64(this))
}

func (this intValue) Size() uint64 {
	return uint64(8)
}

func (this intValue) unwrap() Value {
	return this
}

/*
NumberValue methods.
*/

/*
Handle overflow per http://blog.regehr.org/archives/1139
*/
func (this intValue) Add(n NumberValue) NumberValue {
	switch n := n.(type) {
	case intValue:
		rv := intValue(uint64(this) + uint64(n))
		overFlow := (this < 0 && n < 0 && rv >= 0) || (this >= 0 && n >= 0 && rv < 0)
		if !overFlow {
			return rv
		}
	}

	return floatValue(float64(this) + n.Actual().(float64))
}

func (this intValue) IDiv(n NumberValue) Value {
	var n1 intValue
	switch n := n.(type) {
	case intValue:
		n1 = n
	default:
		n1 = intValue(n.Actual().(float64))
	}

	if n1 == 0 {
		return NULL_VALUE
	} else if n1 == -1 {
		return this.Neg()
	} else {
		return this / n1
	}
}

func (this intValue) IMod(n NumberValue) Value {
	var n1 intValue
	switch n := n.(type) {
	case intValue:
		n1 = n
	default:
		n1 = intValue(n.Actual().(float64))
	}
	if n1 == 0 {
		return NULL_VALUE
	} else {
		return this % n1
	}
}

/*
Handle overflow per
http://stackoverflow.com/questions/1815367/multiplication-of-large-numbers-how-to-catch-overflow
*/
func (this intValue) Mult(n NumberValue) NumberValue {
	switch n := n.(type) {
	case intValue:
		rv := this * n

		// -1 * MinInt64 overflows to MinInt64, as does the division that checks for it
		if this == 0 || (rv/this == n && !(this == -1 && n == math.MinInt64)) {
			return rv
		}
	}

	return floatValue(float64(this) * n.Actual().(float64))
}

func (this intValue) Neg() NumberValue {
	if this == math.MinInt64 {
		return -floatValue(this)
	}

	return -this
}

func (this intValue) Sub(n NumberValue) NumberValue {
	switch n := n.(type) {
	case intValue:
		if n > math.MinInt64 {
			return this.Add(-n)
		}
	}

	return floatValue(float64(this) - n.Actual().(float64))
}

func (this intValue) Int64() int64 {
	return int64(this)
}

func (this intValue) Float64() float64 {
	return float64(this)
}

func IsInt(x float64) bool {
	// out-of-range conversions are platform dependent: arm64 saturates 2^63
	// to MaxInt64, which converts back to 2^63
	return x >= -0x1p63 && x < 0x1p63 && x == float64(int64(x))
}

func IsIntValue(val Value) (int64, bool) {
	actual := val.ActualForIndex()
	switch actual := actual.(type) {
	case float64:
		if IsInt(actual) {
			return int64(actual), true
		}
	case int64:
		return int64(actual), true
	}
	return 0, false
}
