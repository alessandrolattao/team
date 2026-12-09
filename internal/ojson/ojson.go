// Package ojson holds JSON objects that keep the order of their keys, as jq does: the state files the team
// writes (a session's status, an issue's activity) come out with their keys where jq would put them, numbers as
// they were written, and no HTML escaping.
package ojson

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
)

// Object is a JSON object whose keys keep the order they were first set in.
type Object struct {
	keys []string
	vals map[string]any
}

// New returns an empty object.
func New() *Object { return &Object{vals: map[string]any{}} }

// Parse reads one JSON object. Its values are kept as Go values: nested objects as *Object, arrays as []any,
// numbers as json.Number, so they are written back as they were read.
func Parse(data []byte) (*Object, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	o, ok := v.(*Object)
	if !ok {
		return nil, errors.New("not a JSON object")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more than one JSON value")
	}
	return o, nil
}

// ParseValue reads one JSON value of any kind, with the same representation as Parse.
func ParseValue(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return decodeValue(dec)
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			o := New()
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, ok := kt.(string)
				if !ok {
					return nil, errors.New("object key is not a string")
				}
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				o.Set(k, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return o, nil
		case '[':
			list := []any{}
			for dec.More() {
				v, err := decodeValue(dec)
				if err != nil {
					return nil, err
				}
				list = append(list, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return list, nil
		}
		return nil, fmt.Errorf("unexpected %v", t)
	default:
		return tok, nil
	}
}

// Has tells whether the key is set, whatever its value.
func (o *Object) Has(key string) bool {
	_, ok := o.vals[key]
	return ok
}

// Get returns the key's value, nil when it is not set.
func (o *Object) Get(key string) any { return o.vals[key] }

// Set sets the key, keeping its place when it is already there, at the end otherwise.
func (o *Object) Set(key string, v any) {
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = v
}

// Del removes the key.
func (o *Object) Del(key string) {
	if _, ok := o.vals[key]; !ok {
		return
	}
	delete(o.vals, key)
	for i, k := range o.keys {
		if k == key {
			o.keys = append(o.keys[:i], o.keys[i+1:]...)
			break
		}
	}
}

// Keys returns the keys in their order.
func (o *Object) Keys() []string { return append([]string(nil), o.keys...) }

// String returns the key's value as jq -r prints it: a string as it is, a number or a boolean as text, "" for
// null or a key not set, and an array or an object as compact JSON.
func (o *Object) String(key string) string { return Text(o.vals[key]) }

// Text is a value as jq -r prints it, "" for null.
func Text(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return t.String()
	case bool:
		return strconv.FormatBool(t)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	default:
		return string(Marshal(t))
	}
}

// Int returns the key's value as a whole number, and whether it is one.
func (o *Object) Int(key string) (int64, bool) {
	switch t := o.vals[key].(type) {
	case json.Number:
		n, err := t.Int64()
		if err == nil {
			return n, true
		}
		f, err := t.Float64()
		if err != nil {
			return 0, false
		}
		return int64(f), true
	case int:
		return int64(t), true
	case int64:
		return t, true
	}
	return 0, false
}

// Truthy tells whether the key's value is neither null nor false, as jq tests it.
func (o *Object) Truthy(key string) bool {
	switch t := o.vals[key].(type) {
	case nil:
		return false
	case bool:
		return t
	}
	return true
}

// MarshalJSON writes the object compact, its keys in their order.
func (o *Object) MarshalJSON() ([]byte, error) { return Marshal(o), nil }

// Marshal writes a value compact, as jq -c does: keys in their order, no HTML escaping.
func Marshal(v any) []byte {
	var b bytes.Buffer
	write(&b, v)
	return b.Bytes()
}

// Indent writes a value as jq prints it without -c: two spaces per level.
func Indent(v any) []byte {
	var b bytes.Buffer
	if err := json.Indent(&b, Marshal(v), "", "  "); err != nil {
		return Marshal(v)
	}
	return b.Bytes()
}

func write(b *bytes.Buffer, v any) {
	switch t := v.(type) {
	case *Object:
		if t == nil {
			b.WriteString("null")
			return
		}
		b.WriteByte('{')
		for i, k := range t.keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeString(b, k)
			b.WriteByte(':')
			write(b, t.vals[k])
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			write(b, e)
		}
		b.WriteByte(']')
	case []string:
		b.WriteByte('[')
		for i, e := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			writeString(b, e)
		}
		b.WriteByte(']')
	case string:
		writeString(b, t)
	case json.Number:
		b.WriteString(t.String())
	case nil:
		b.WriteString("null")
	default:
		var e bytes.Buffer
		enc := json.NewEncoder(&e)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(t); err != nil {
			b.WriteString("null")
			return
		}
		b.Write(bytes.TrimRight(e.Bytes(), "\n"))
	}
}

func writeString(b *bytes.Buffer, s string) {
	var e bytes.Buffer
	enc := json.NewEncoder(&e)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	b.Write(bytes.TrimRight(e.Bytes(), "\n"))
}
