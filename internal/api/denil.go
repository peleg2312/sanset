package api

import (
	"encoding"
	"encoding/json"
	"reflect"
	"sync"
)

// denil returns v with every nil slice and nil map replaced by an empty one,
// so the JSON carries [] and {} where Go's encoder would write null. A list
// that is empty at a quiet site (no alerts, no events, no zones read yet) then
// reaches the UI as a list, not as null that a page calls .length or .filter on
// (the page showed "This page hit an error"). Nothing is changed in place: a
// changed struct, slice or map is copied, so answers shared between requests
// stay as they are. Values that marshal themselves (time.Time, json.Marshaler)
// and []byte are left alone; pointers stay null.
func denil(v any) any {
	if v == nil {
		return nil
	}
	rv := reflect.ValueOf(v)
	if !denilNeeds(rv.Type()) {
		return v
	}
	out, changed := denilWalk(rv)
	if !changed {
		return v
	}
	return out.Interface()
}

var denilMemo sync.Map // reflect.Type -> bool

func denilNeeds(t reflect.Type) bool {
	if b, ok := denilMemo.Load(t); ok {
		return b.(bool)
	}
	b := denilNeedsRec(t, map[reflect.Type]bool{})
	denilMemo.Store(t, b)
	return b
}

var (
	jsonMarshalerT = reflect.TypeFor[json.Marshaler]()
	textMarshalerT = reflect.TypeFor[encoding.TextMarshaler]()
)

func denilSelfMarshals(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	return t.Implements(jsonMarshalerT) || p.Implements(jsonMarshalerT) || t.Implements(textMarshalerT) || p.Implements(textMarshalerT)
}

func denilNeedsRec(t reflect.Type, seen map[reflect.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	if denilSelfMarshals(t) {
		return false
	}
	switch t.Kind() {
	case reflect.Slice:
		return t.Elem().Kind() != reflect.Uint8
	case reflect.Map, reflect.Interface:
		return true
	case reflect.Ptr:
		return denilNeedsRec(t.Elem(), seen)
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.IsExported() && f.Tag.Get("json") != "-" && denilNeedsRec(f.Type, seen) {
				return true
			}
		}
	}
	return false
}

func denilWalk(v reflect.Value) (reflect.Value, bool) {
	t := v.Type()
	if !denilNeeds(t) {
		return v, false
	}
	switch t.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			return v, false
		}
		e, ch := denilWalk(v.Elem())
		if !ch {
			return v, false
		}
		n := reflect.New(t).Elem()
		n.Set(e)
		return n, true
	case reflect.Ptr:
		if v.IsNil() {
			return v, false
		}
		e, ch := denilWalk(v.Elem())
		if !ch {
			return v, false
		}
		p := reflect.New(t.Elem())
		p.Elem().Set(e)
		return p, true
	case reflect.Slice:
		if v.IsNil() {
			return reflect.MakeSlice(t, 0, 0), true
		}
		if !denilNeeds(t.Elem()) {
			return v, false
		}
		var n reflect.Value
		for i := 0; i < v.Len(); i++ {
			e, ch := denilWalk(v.Index(i))
			if !ch {
				continue
			}
			if !n.IsValid() {
				n = reflect.MakeSlice(t, v.Len(), v.Len())
				reflect.Copy(n, v)
			}
			n.Index(i).Set(e)
		}
		if !n.IsValid() {
			return v, false
		}
		return n, true
	case reflect.Map:
		if v.IsNil() {
			return reflect.MakeMap(t), true
		}
		if !denilNeeds(t.Elem()) {
			return v, false
		}
		var n reflect.Value
		for it := v.MapRange(); it.Next(); {
			e, ch := denilWalk(it.Value())
			if !ch {
				continue
			}
			if !n.IsValid() {
				n = reflect.MakeMapWithSize(t, v.Len())
				for j := v.MapRange(); j.Next(); {
					n.SetMapIndex(j.Key(), j.Value())
				}
			}
			n.SetMapIndex(it.Key(), e)
		}
		if !n.IsValid() {
			return v, false
		}
		return n, true
	case reflect.Struct:
		var n reflect.Value
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() || f.Tag.Get("json") == "-" {
				continue
			}
			e, ch := denilWalk(v.Field(i))
			if !ch {
				continue
			}
			if !n.IsValid() {
				n = reflect.New(t).Elem()
				n.Set(v)
			}
			n.Field(i).Set(e)
		}
		if !n.IsValid() {
			return v, false
		}
		return n, true
	}
	return v, false
}
