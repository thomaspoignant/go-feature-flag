package launchdarkly

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
)

// exactFields returns a compact document that only has the fields of the native types, written exactly like them and
// once. Otherwise encoding/json would also read "On" as "on", and the SDKs do not.
func exactFields(raw []byte) ([]byte, error) {
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return nil, err
	}
	return filterFields(compact.Bytes(), reflect.TypeFor[nativeData]()), nil
}

func filterFields(data []byte, t reflect.Type) []byte {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if len(data) == 0 {
		return data
	}
	switch {
	case t.Kind() == reflect.Struct && data[0] == '{':
		fields := map[string]reflect.Type{}
		structFields(t, fields)
		return filterObject(data, func(key string) reflect.Type { return fields[key] })
	case t.Kind() == reflect.Map && data[0] == '{' && t.Elem().Kind() == reflect.Pointer:
		return filterObject(data, func(string) reflect.Type { return t.Elem() })
	case t.Kind() == reflect.Slice && data[0] == '[' && t.Elem().Kind() == reflect.Struct:
		var out [][]byte
		for i := 1; i < len(data)-1; {
			end := valueEnd(data, i)
			out = append(out, filterFields(data[i:end], t.Elem()))
			i = end + 1
		}
		return bytes.Join([][]byte{[]byte("["), bytes.Join(out, []byte(",")), []byte("]")}, nil)
	}
	return data
}

// filterObject keeps the members that have a type. The last one wins when a key is there twice.
func filterObject(data []byte, typeOf func(key string) reflect.Type) []byte {
	var out [][]byte
	position := map[string]int{}
	members(data, func(key string, value []byte) bool {
		t := typeOf(key)
		if t == nil {
			return true
		}
		member := append(append(quote(key), ':'), filterFields(value, t)...)
		if i, ok := position[key]; ok {
			out[i] = member
			return true
		}
		position[key] = len(out)
		out = append(out, member)
		return true
	})
	return bytes.Join([][]byte{[]byte("{"), bytes.Join(out, []byte(",")), []byte("}")}, nil)
}

func structFields(t reflect.Type, out map[string]reflect.Type) {
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous {
			structFields(f.Type, out)
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		out[name] = f.Type
	}
}

// jsonNull is the text of a null in a document.
const jsonNull = "null"

// missingFields calls report with the path of each required field that is missing or null, and of each null in a list.
// data is a compact document of type t.
func missingFields(data []byte, t reflect.Type, path string, report func(path string)) {
	null := string(data) == jsonNull
	switch {
	case t.Kind() == reflect.Struct && !null:
		present := map[string][]byte{}
		members(data, func(key string, value []byte) bool {
			present[key] = value
			return true
		})
		if path != "" {
			path += "."
		}
		missingMembers(present, t, path, report)
	case t.Kind() == reflect.Slice && !null && t.Elem().Kind() != reflect.Interface:
		n := 0
		for i := 1; i < len(data)-1; n++ {
			end := valueEnd(data, i)
			item := path + "[" + strconv.Itoa(n) + "]"
			if string(data[i:end]) == jsonNull {
				report(item)
			} else {
				missingFields(data[i:end], t.Elem(), item, report)
			}
			i = end + 1
		}
	}
}

func missingMembers(present map[string][]byte, t reflect.Type, path string, report func(path string)) {
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Anonymous {
			missingMembers(present, f.Type, path, report)
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		value, ok := present[name]
		if !ok || string(value) == jsonNull {
			if need := f.Tag.Get("sdk"); need == "required" || ok && need == "not null" {
				report(path + name)
			}
			continue
		}
		of := f.Type
		if of.Kind() == reflect.Pointer {
			of = of.Elem()
		}
		missingFields(value, of, path+name, report)
	}
}

// eachNumber calls visit with each number of a compact document, as it is written.
func eachNumber(data []byte, visit func(text string)) {
	for i := 0; i < len(data); i++ {
		if data[i] == '"' {
			i = valueEnd(data, i) - 1
			continue
		}
		if data[i] != '-' && (data[i] < '0' || data[i] > '9') {
			continue
		}
		start := i
		for i < len(data) && strings.IndexByte("+-.eE0123456789", data[i]) >= 0 {
			i++
		}
		visit(string(data[start:i]))
		i--
	}
}
