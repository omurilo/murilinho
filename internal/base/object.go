package base

import (
	"encoding/json"
	"math"
	"strconv"
)

// Object is a JSON object, as it comes from Slack, an engine or a page.
type Object map[string]any

// Str returns a text field, or nothing.
func (o Object) Str(k string) string { v, _ := o[k].(string); return v }

// Has reports whether a field came with something in it.
func (o Object) Has(k string) bool {
	switch v := o[k].(type) {
	case nil:
		return false
	case string:
		return v != ""
	case bool:
		return v
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	case float64:
		return v != 0
	}
	return true
}

// Map reads a value as an object, or nil.
func Map(v any) Object {
	switch x := v.(type) {
	case Object:
		return x
	case map[string]any:
		return Object(x)
	}
	return nil
}

// Items reads a value as a list of objects. What is not one is left out.
func Items(v any) []Object {
	if items, ok := v.([]Object); ok {
		return items
	}
	rows, _ := v.([]any)
	out := make([]Object, 0, len(rows))
	for _, item := range rows {
		if o := Map(item); o != nil {
			out = append(out, o)
		}
	}
	return out
}

// JSON writes a value as text, or nothing when it cannot.
func JSON(v any) string { b, _ := json.Marshal(v); return string(b) }

// Parse reads a text as an object, or nil.
func Parse(text string) Object {
	var o Object
	if json.Unmarshal([]byte(text), &o) != nil {
		return nil
	}
	return o
}

// Number reads a whole number, or zero.
func Number(x any) int {
	switch v := x.(type) {
	case int:
		return v
	case float64:
		if v == float64(int(v)) {
			return int(v)
		}
	case json.Number:
		n, _ := strconv.Atoi(string(v))
		return n
	}
	return 0
}

// Amount reads a number that cannot be negative.
func Amount(v any) (float64, bool) {
	var n float64
	switch x := v.(type) {
	case float64:
		n = x
	case int:
		n = float64(x)
	case json.Number:
		var err error
		n, err = x.Float64()
		if err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return n, n >= 0 && !math.IsNaN(n) && !math.IsInf(n, 0)
}

// Pick copies only these fields.
func Pick(e Object, keys ...string) Object {
	m := Object{}
	for _, k := range keys {
		if v, ok := e[k]; ok {
			m[k] = v
		}
	}
	return m
}

// Strings reads a value as a list of texts.
func Strings(v any) (out []string) {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
	}
	return
}
