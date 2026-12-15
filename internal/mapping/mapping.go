// Package mapping validates and converts input against a base.Vars
// definition: required and default values, aliases, nested objects and
// arrays, built-in and registered types, and codecs. Registered types and
// codecs come from the caller through Env.
package mapping

import (
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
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
	base.Var
	name     string
	required bool  // a nil or empty value is an error
	children *Plan // nil without Children
}

// Apply maps data into out (a new Map when nil).
func (p *Plan) Apply(env Env, data, out base.Map) (base.Map, *Error) {
	if out == nil {
		out = base.Map{}
	}
	return p.apply(env, data, out, "")
}

// Compile turns a definition into a reusable Plan.
func Compile(config base.Vars) *Plan {
	plan := &Plan{fields: make([]field, 0, len(config))}
	for _, name := range slices.Sorted(maps.Keys(config)) {
		field := field{Var: config[name], name: name}
		field.required = field.Required && !field.Nullable
		if len(field.Children) > 0 {
			field.children = Compile(field.Children)
		}
		plan.fields = append(plan.fields, field)
	}
	return plan
}

func (p *Plan) apply(env Env, data base.Map, out base.Map, prefix string) (base.Map, *Error) {
	for index := range p.fields {
		field := &p.fields[index]
		value, found := lookupValue(data, field.name, field.Alias)
		if !found && field.Default == nil {
			if field.required {
				return out, field.missing(prefix)
			}
			continue
		}
		value, err := field.apply(env, value, prefix)
		if err != nil {
			return out, err
		}
		out[field.name] = value
	}
	return out, nil
}

// apply maps one value that is present or has a default.
func (f *field) apply(env Env, value any, prefix string) (any, *Error) {
	if IsEmpty(value) {
		if f.Default != nil {
			value = resolveMappingDefault(f.Default)
		} else if f.required {
			return nil, f.missing(prefix)
		}
	}
	if isNilMappingValue(value) {
		return f.null(prefix)
	}
	if f.Decode != "" {
		decoded, err := env.Decode(f.Decode, value)
		if err != nil {
			return nil, f.invalid(prefix, err)
		}
		if decoded == nil {
			return f.null(prefix)
		}
		value = decoded
	}
	if f.children != nil {
		if isStructuredMappingType(f.Type) && isTextMappingValue(value) {
			decoded, err := env.Decode("json", value)
			if err != nil {
				return nil, f.invalid(prefix, err)
			}
			value = decoded
		}
		mapped, failure := mapChildren(env, f.children, value, f.path(prefix), f.Error)
		if failure != nil {
			return nil, failure
		}
		value = mapped
	}
	converted, err := convert(env, f.Type, value, &f.Var)
	if err != nil {
		return nil, f.invalid(prefix, err)
	}
	if f.Valid != nil && !f.Valid(converted, f.Var) {
		return nil, newError(f.Error, 400, "invalid argument: "+f.path(prefix))
	}
	if f.Value != nil {
		converted = f.Value(converted, f.Var)
	}
	if f.required && f.Default == nil && IsEmpty(converted) {
		return nil, f.missing(prefix)
	}
	if isNilMappingValue(converted) {
		return f.null(prefix)
	}
	if f.Encode != "" && f.Decode == "" {
		if converted, err = env.Encode(f.Encode, converted); err != nil {
			return nil, f.invalid(prefix, err)
		}
	}
	return converted, nil
}

// null is the result of a nil value: an error when the field is required.
func (f *field) null(prefix string) (any, *Error) {
	if f.required {
		return nil, f.missing(prefix)
	}
	return nil, nil
}

// path names the field in errors. A top-level field may have a display Name.
func (f *field) path(prefix string) string {
	if prefix != "" {
		return prefix + "." + f.name
	}
	if name := strings.TrimSpace(f.Name); name != "" {
		return name
	}
	return f.name
}

func (f *field) missing(prefix string) *Error {
	custom := f.Empty
	if custom == nil {
		custom = f.Error
	}
	return newError(custom, 400, "missing argument: "+f.path(prefix))
}

func (f *field) invalid(prefix string, err error) *Error {
	return newError(f.Error, 400, mappingValueError(f.path(prefix), err.Error()))
}

func newError(custom any, code int, message string) *Error {
	return &Error{Custom: custom, Code: code, Message: message}
}

func mapChildren(env Env, plan *Plan, value any, path string, custom any) (any, *Error) {
	raw := reflect.ValueOf(value)
	if raw.IsValid() && (raw.Kind() == reflect.Slice || raw.Kind() == reflect.Array) {
		result := make([]any, 0, raw.Len())
		for index := 0; index < raw.Len(); index++ {
			mapped, err := mapObject(env, plan, raw.Index(index).Interface(), path+"["+strconv.Itoa(index)+"]", custom)
			if err != nil {
				return nil, err
			}
			result = append(result, mapped)
		}
		return result, nil
	}
	return mapObject(env, plan, value, path, custom)
}

func mapObject(env Env, plan *Plan, value any, path string, custom any) (any, *Error) {
	item, ok := asMapValue(value)
	if !ok {
		return nil, newError(custom, 400, mappingValueError(path, "expected object"))
	}
	return plan.apply(env, item, base.Map{}, path)
}

func convert(env Env, typeName string, value any, definition *base.Var) (any, error) {
	if definition.Value != nil {
		return value, nil
	}
	typeName = strings.ToLower(strings.TrimSpace(typeName))
	if typeName == "" || typeName == "any" {
		return value, nil
	}
	if elementType, ok := mappingArrayElementType(typeName); ok {
		if isTextMappingValue(value) {
			decoded, err := env.Decode("json", value)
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
			converted[index], err = convert(env, elementType, raw.Index(index).Interface(), &base.Var{})
			if err != nil {
				return nil, err
			}
		}
		return converted, nil
	}
	if valid, convertValue, ok := env.Type(typeName); ok && (valid != nil || convertValue != nil) {
		if valid != nil && !valid(value, *definition) {
			return nil, fmt.Errorf("invalid value")
		}
		if convertValue != nil {
			return convertValue(value, *definition), nil
		}
		return value, nil
	}
	switch typeName {
	case "string", "text":
		if bytes, ok := value.([]byte); ok {
			return string(bytes), nil
		}
		return textValue(value), nil
	case "bool", "boolean":
		return strconv.ParseBool(textValue(value))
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
		return strconv.ParseFloat(textValue(value), bits)
	case "json", "jsonb", "object", "map":
		if isTextMappingValue(value) {
			return env.Decode("json", value)
		}
	}
	return value, nil
}

// textValue is fmt.Sprint without formatting a string again.
func textValue(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprint(value)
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
	return textValue(value)
}

func mappingArrayElementType(typeName string) (string, bool) {
	if typeName == "array" {
		return "any", true
	}
	if element, ok := strings.CutPrefix(typeName, "[]"); ok {
		return element, true
	}
	if strings.HasPrefix(typeName, "[") && strings.HasSuffix(typeName, "]") {
		return strings.TrimSuffix(strings.TrimPrefix(typeName, "["), "]"), true
	}
	return "", false
}
