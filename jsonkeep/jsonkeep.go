// Package jsonkeep writes a struct back over the JSON object it was read from without losing the members the struct has
// no field for, so a binary built without some fields leaves alone what another binary stored in them.
package jsonkeep

import (
	"cmp"
	"encoding"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"sync"
)

// Unknown returns the members of the JSON object data that t, a struct type, has no field for; nil when there are none.
func Unknown(data []byte, t reflect.Type) (map[string]json.RawMessage, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return nil, err
	}
	fields := fieldsOf(t)
	var unknown map[string]json.RawMessage
	for name, value := range members {
		if known(fields, name) {
			continue
		}
		if unknown == nil {
			unknown = map[string]json.RawMessage{}
		}
		unknown[name] = value
	}
	return unknown, nil
}

// Marshal is json.Marshal of v, a struct, with extra's members after v's own.
func Marshal(v any, extra map[string]json.RawMessage) ([]byte, error) {
	data, err := json.Marshal(v)
	if err != nil || len(extra) == 0 {
		return data, err
	}
	if len(data) < 2 || data[0] != '{' {
		return nil, fmt.Errorf("jsonkeep: %T is not written as a JSON object", v)
	}
	more, err := json.Marshal(extra)
	if err != nil {
		return nil, err
	}
	if len(data) == 2 {
		return more, nil
	}
	return append(append(data[:len(data)-1], ','), more[1:]...), nil
}

// Overlay returns object with v, a struct, written over it: a member v's type has a field for takes v's value or goes,
// any other stays, and an object member whose field is a struct is overlaid the same way.
func Overlay(object map[string]json.RawMessage, v any) (map[string]json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var modeled map[string]json.RawMessage
	if err := json.Unmarshal(data, &modeled); err != nil {
		return nil, err
	}
	out, _, err := overlay(object, modeled, reflect.TypeOf(v))
	return out, err
}

// overlay reports whether out holds, at any depth, a member t has no field for; an object member holding none is taken
// from modeled as written, in its order.
func overlay(object, modeled map[string]json.RawMessage, t reflect.Type) (out map[string]json.RawMessage, kept bool, err error) {
	fields := fieldsOf(t)
	out = make(map[string]json.RawMessage, len(object)+len(modeled))
	for name, value := range object {
		if !known(fields, name) {
			out[name], kept = value, true
		}
	}
	for name, field := range fields {
		value, set := modeled[name]
		if nested := memberwise(field); nested != nil {
			var have, want map[string]json.RawMessage
			if json.Unmarshal(object[name], &have) == nil && have != nil && (!set || json.Unmarshal(value, &want) == nil) {
				merged, keptNested, err := overlay(have, want, nested)
				if err != nil {
					return nil, false, err
				}
				if keptNested {
					if out[name], err = json.Marshal(merged); err != nil {
						return nil, false, err
					}
					kept = true
					continue
				}
			}
		}
		if set {
			out[name] = value
		}
	}
	return out, kept, nil
}

// known reports whether encoding/json decodes a member named name into one of fields: one it names exactly, or else one
// it names equal under Unicode case folding, as encoding/json matches names. Such a member is the field's, never kept.
func known(fields map[string]reflect.Type, name string) bool {
	if _, ok := fields[name]; ok {
		return true
	}
	for field := range fields {
		if strings.EqualFold(field, name) {
			return true
		}
	}
	return false
}

var (
	jsonMarshaler = reflect.TypeFor[json.Marshaler]()
	textMarshaler = reflect.TypeFor[encoding.TextMarshaler]()
)

// memberwise is the struct type t is or points to when encoding/json writes it a field at a time, else nil.
func memberwise(t reflect.Type) reflect.Type {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	for _, m := range []reflect.Type{jsonMarshaler, textMarshaler} {
		if t.Implements(m) || reflect.PointerTo(t).Implements(m) {
			return nil
		}
	}
	return t
}

var fieldCache sync.Map

// fieldsOf maps each member name encoding/json uses for t, a struct type or a pointer to one, to its field's type.
func fieldsOf(t reflect.Type) map[string]reflect.Type {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if fields, ok := fieldCache.Load(t); ok {
		return fields.(map[string]reflect.Type)
	}
	fields := map[string]reflect.Type{}
	promoted := map[string]reflect.Type{}
	for f := range t.Fields() {
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		embedded := f.Type
		if embedded.Kind() == reflect.Pointer {
			embedded = embedded.Elem()
		}
		switch {
		case f.Anonymous && name == "" && embedded.Kind() == reflect.Struct:
			maps.Copy(promoted, fieldsOf(embedded))
		case f.IsExported():
			fields[cmp.Or(name, f.Name)] = f.Type
		}
	}
	for name, field := range promoted {
		if _, ok := fields[name]; !ok {
			fields[name] = field
		}
	}
	fieldCache.Store(t, fields)
	return fields
}
