// Package mapping validates and converts input against a base.Vars
// definition: required and default values, aliases, nested objects and
// arrays, built-in and registered types, and codecs. Registered types and
// codecs come from the caller through Env.
package mapping

import (
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"

	base "github.com/dubi-project/dubi-go/base"
)

// Env supplies what the dubi package registers: custom types and codecs.
type Env interface {
	// Type returns a registered type's validator and converter.
	Type(name string) (valid func(base.Any, base.Var) bool, value func(base.Any, base.Var) base.Any, ok bool)
	Decode(codec string, value any) (any, error)
	Encode(codec string, value any) (any, error)
}

// Error is a mapping failure. Custom is the definition's Error or Empty
// value (a Res, an error or a message) when it has one.
type Error struct {
	Custom  any
	Code    int
	Message string
}

func (e *Error) Error() string { return e.Message }

// Plan is a compiled definition. It is safe for concurrent use as long as
// the definition is not changed after Compile.
type Plan struct {
	fields []field
}

type field struct {
	name       string
	definition base.Var
	children   *Plan
}

// Apply maps data into out (a new Map when nil).
func (p *Plan) Apply(env Env, data, out base.Map) (base.Map, *Error) {
	if out == nil {
		out = base.Map{}
	}
	return p.apply(env, data, out, "")
}

func missing(definition base.Var, path string) *Error {
	custom := definition.Empty
	if custom == nil {
		custom = definition.Error
	}
	return newError(custom, 400, "missing argument: "+path)
}

func newError(custom any, code int, message string) *Error {
	return &Error{Custom: custom, Code: code, Message: message}
}

// Compile turns a definition into a reusable Plan.
func Compile(config base.Vars) *Plan {
	keys := mappingKeys(config)
	plan := &Plan{fields: make([]field, 0, len(keys))}
	for _, key := range keys {
		definition := config[key]
		field := field{name: key, definition: definition}
		if len(definition.Children) > 0 {
			field.children = Compile(definition.Children)
		}
		plan.fields = append(plan.fields, field)
	}
	return plan
}

func (p *Plan) apply(env Env, data base.Map, out base.Map, prefix string) (base.Map, *Error) {
	if data == nil {
		data = base.Map{}
	}
	for _, field := range p.fields {
		key := field.name
		definition := field.definition
		path := mappingPath(prefix, key)
		if prefix == "" && strings.TrimSpace(definition.Name) != "" {
			path = strings.TrimSpace(definition.Name)
		}
		value, found := lookupValue(data, key, definition.Alias)
		if !found {
			if definition.Default != nil {
				value, found = resolveMappingDefault(definition.Default), true
			} else if definition.Required && !definition.Nullable {
				return out, missing(definition, path)
			} else if definition.Nullable {
				continue
			} else {
				continue
			}
		}
		if definition.Default != nil && IsEmpty(value) {
			value = resolveMappingDefault(definition.Default)
		}
		if definition.Required && !definition.Nullable && definition.Default == nil && IsEmpty(value) {
			return out, missing(definition, path)
		}
		if value == nil && definition.Nullable {
			out[key] = nil
			continue
		}
		if isNilMappingValue(value) {
			if definition.Required && !definition.Nullable {
				return out, missing(definition, path)
			}
			out[key] = nil
			continue
		}
		decoded := false
		if definition.Decode != "" {
			decodedValue, err := env.Decode(definition.Decode, value)
			if err != nil {
				return out, newError(definition.Error, 400, mappingValueError(path, err.Error()))
			}
			value = decodedValue
			decoded = true
		}
		if value == nil {
			if definition.Required && !definition.Nullable {
				return out, missing(definition, path)
			}
			out[key] = nil
			continue
		}
		if len(definition.Children) > 0 {
			if isStructuredMappingType(definition.Type) && isTextMappingValue(value) {
				decoded, err := env.Decode("json", value)
				if err != nil {
					return out, newError(definition.Error, 400, mappingValueError(path, err.Error()))
				}
				value = decoded
			}
			converted, result := mapChildren(env, field.children, value, path, definition.Error)
			if result != nil {
				return out, result
			}
			value = converted
		}
		converted, err := convert(env, definition.Type, value, definition)
		if err != nil {
			return out, newError(definition.Error, 400, mappingValueError(path, err.Error()))
		}
		if definition.Valid != nil && !definition.Valid(converted, definition) {
			return out, newError(definition.Error, 400, "invalid argument: "+path)
		}
		if definition.Value != nil {
			converted = definition.Value(converted, definition)
		}
		if definition.Required && !definition.Nullable && definition.Default == nil && IsEmpty(converted) {
			return out, missing(definition, path)
		}
		if isNilMappingValue(converted) {
			if definition.Required && !definition.Nullable {
				return out, missing(definition, path)
			}
			out[key] = nil
			continue
		}
		if definition.Encode != "" && !decoded {
			encoded, err := env.Encode(definition.Encode, converted)
			if err != nil {
				return out, newError(definition.Error, 400, mappingValueError(path, err.Error()))
			}
			converted = encoded
		}
		out[key] = converted
	}
	return out, nil
}

func mapChildren(env Env, plan *Plan, value any, path string, custom any) (any, *Error) {
	raw := reflect.ValueOf(value)
	if raw.IsValid() && (raw.Kind() == reflect.Slice || raw.Kind() == reflect.Array) {
		result := make([]any, 0, raw.Len())
		for index := 0; index < raw.Len(); index++ {
			item, ok := asMapValue(raw.Index(index).Interface())
			if !ok {
				return nil, newError(custom, 400, mappingValueError(path+"["+strconv.Itoa(index)+"]", "expected object"))
			}
			mapped, res := plan.apply(env, item, base.Map{}, path+"["+strconv.Itoa(index)+"]")
			if res != nil {
				return nil, res
			}
			result = append(result, mapped)
		}
		return result, nil
	}
	item, ok := asMapValue(value)
	if !ok {
		return nil, newError(custom, 400, mappingValueError(path, "expected object"))
	}
	mapped, res := plan.apply(env, item, base.Map{}, path)
	return mapped, res
}

func convert(env Env, typeName string, value any, definition base.Var) (any, error) {
	if definition.Value != nil {
		return value, nil
	}
	typeName = strings.ToLower(strings.TrimSpace(typeName))
	if typeName == "" || typeName == "any" {
		return value, nil
	}
	if elementType, ok := mappingArrayElementType(typeName); ok {
		if text, ok := value.(string); ok {
			decoded, err := env.Decode("json", text)
			if err != nil {
				return nil, err
			}
			value = decoded
		} else if bytes, ok := value.([]byte); ok {
			decoded, err := env.Decode("json", bytes)
			if err != nil {
				return nil, err
			}
			value = decoded
		}
		raw := reflect.ValueOf(value)
		if !raw.IsValid() || (raw.Kind() != reflect.Slice && raw.Kind() != reflect.Array) {
			return nil, fmt.Errorf("expected array")
		}
		converted := make([]any, raw.Len())
		for index := 0; index < raw.Len(); index++ {
			var err error
			converted[index], err = convert(env, elementType, raw.Index(index).Interface(), base.Var{})
			if err != nil {
				return nil, err
			}
		}
		return converted, nil
	}
	if valid, convertValue, ok := env.Type(typeName); ok && (valid != nil || convertValue != nil) {
		if valid != nil && !valid(value, definition) {
			return nil, fmt.Errorf("invalid value")
		}
		if convertValue != nil {
			return convertValue(value, definition), nil
		}
		return value, nil
	}
	switch typeName {
	case "string", "text":
		if bytes, ok := value.([]byte); ok {
			return string(bytes), nil
		}
		return fmt.Sprint(value), nil
	case "bool", "boolean":
		return strconv.ParseBool(fmt.Sprint(value))
	case "int", "int8", "int16", "int32", "int64":
		bits := 64
		if len(typeName) > 3 {
			bits, _ = strconv.Atoi(typeName[3:])
		}
		return strconv.ParseInt(integerText(value), 10, bits)
	case "uint", "uint8", "uint16", "uint32", "uint64":
		bits := 64
		if len(typeName) > 4 {
			bits, _ = strconv.Atoi(typeName[4:])
		}
		return strconv.ParseUint(integerText(value), 10, bits)
	case "float", "float32", "float64":
		bits := 64
		if len(typeName) > 5 {
			bits, _ = strconv.Atoi(typeName[5:])
		}
		return strconv.ParseFloat(fmt.Sprint(value), bits)
	case "json", "jsonb", "object", "map":
		if _, ok := value.(string); ok {
			return env.Decode("json", value)
		}
		if _, ok := value.([]byte); ok {
			return env.Decode("json", value)
		}
		return value, nil
	}
	return value, nil
}

func mappingPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

func mappingValueError(path, message string) string {
	if path == "" {
		return message
	}
	return path + ": " + message
}

func resolveMappingDefault(value any) any {
	if value == nil {
		return nil
	}
	raw := reflect.ValueOf(value)
	if raw.Kind() != reflect.Func || raw.IsNil() || raw.Type().NumIn() != 0 || raw.Type().NumOut() != 1 {
		return value
	}
	return raw.Call(nil)[0].Interface()
}

func mappingKeys(config base.Vars) []string {
	keys := make([]string, 0, len(config))
	for key := range config {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func IsEmpty(value any) bool {
	if isNilMappingValue(value) {
		return true
	}
	switch item := value.(type) {
	case string:
		return strings.TrimSpace(item) == ""
	case []byte:
		return len(item) == 0
	}
	raw := reflect.ValueOf(value)
	switch raw.Kind() {
	case reflect.Map, reflect.Slice, reflect.Array:
		return raw.Len() == 0
	}
	return false
}

func isNilMappingValue(value any) bool {
	if value == nil {
		return true
	}
	raw := reflect.ValueOf(value)
	switch raw.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return raw.IsNil()
	default:
		return false
	}
}

func isTextMappingValue(value any) bool {
	switch value.(type) {
	case string, []byte:
		return true
	default:
		return false
	}
}

func isStructuredMappingType(typeName string) bool {
	typeName = strings.ToLower(strings.TrimSpace(typeName))
	if typeName == "json" || typeName == "jsonb" || typeName == "object" || typeName == "map" {
		return true
	}
	_, ok := mappingArrayElementType(typeName)
	return ok
}

func asMapValue(value any) (base.Map, bool) {
	switch item := value.(type) {
	case base.Map:
		return item, true
	case map[string]any:
		return base.Map(item), true
	}
	raw := reflect.ValueOf(value)
	if !raw.IsValid() || raw.Kind() != reflect.Map || raw.Type().Key().Kind() != reflect.String {
		return nil, false
	}
	result := base.Map{}
	iterator := raw.MapRange()
	for iterator.Next() {
		result[iterator.Key().String()] = iterator.Value().Interface()
	}
	return result, true
}

func lookupValue(data base.Map, name string, aliases []string) (any, bool) {
	if value, ok := data[name]; ok {
		return value, true
	}
	for _, alias := range aliases {
		if value, ok := data[alias]; ok {
			return value, true
		}
	}
	return nil, false
}

// Format integral floats without exponent notation or rounding to a shorter
// decimal value. ParseInt/ParseUint still validate fractions and integer bounds.
func integerText(value any) string {
	raw := reflect.ValueOf(value)
	if raw.IsValid() && (raw.Kind() == reflect.Float32 || raw.Kind() == reflect.Float64) {
		number := raw.Float()
		if number == 0 {
			return "0"
		}
		if math.Trunc(number) == number {
			return strconv.FormatFloat(number, 'f', 0, 64)
		}
	}
	return fmt.Sprint(value)
}

func mappingArrayElementType(typeName string) (string, bool) {
	if typeName == "array" {
		return "any", true
	}
	if strings.HasPrefix(typeName, "[]") {
		return strings.TrimPrefix(typeName, "[]"), true
	}
	if strings.HasPrefix(typeName, "[") && strings.HasSuffix(typeName, "]") {
		return strings.TrimSuffix(strings.TrimPrefix(typeName, "["), "]"), true
	}
	return "", false
}
