// Package codec keeps the registered codecs: named encoders and decoders,
// with json, text and base64 built in.
package codec

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	base "github.com/dubi-project/dubi-go/base"
)

// Codec is a named encoder and decoder.
type Codec struct {
	Name   string
	Alias  []string
	Encode func(base.Any) (base.Any, error)
	Decode func(base.Any, base.Any) (base.Any, error)
}

func (Codec) Scope() string    { return "codec" }
func (Codec) Foundation() bool { return true }

// Codecs groups named codecs for bulk registration.
type Codecs map[string]Codec

func (items Codecs) Registrations() map[string]any {
	entries := make(map[string]any, len(items))
	for name, value := range items {
		entries[name] = value
	}
	return entries
}

// Registry holds codecs by lower-case name and alias.
type Registry struct {
	codecs map[string]Codec
}

// New returns a Registry with the built-in codecs.
func New() *Registry { return &Registry{codecs: builtins()} }

// Reset drops registered codecs, keeping the built-in ones.
func (r *Registry) Reset() { r.codecs = builtins() }

// Register adds a codec under name and its aliases.
func (r *Registry) Register(name string, item Codec) {
	if item.Name == "" {
		item.Name = name
	}
	for _, key := range append([]string{name}, item.Alias...) {
		key = strings.ToLower(strings.TrimSpace(key))
		if key != "" {
			r.codecs[key] = item
		}
	}
}

// Encode encodes value with the named codec.
func (r *Registry) Encode(name string, value base.Any) (base.Any, error) {
	item, ok := r.codecs[strings.ToLower(strings.TrimSpace(name))]
	if !ok || item.Encode == nil {
		return nil, fmt.Errorf("dubi: codec %q is not registered", name)
	}
	return item.Encode(value)
}

// Decode decodes data with the named codec, into target when given.
func (r *Registry) Decode(name string, data base.Any, target base.Any) (base.Any, error) {
	item, ok := r.codecs[strings.ToLower(strings.TrimSpace(name))]
	if !ok || item.Decode == nil {
		return nil, fmt.Errorf("dubi: codec %q is not registered", name)
	}
	return item.Decode(data, target)
}

func builtins() map[string]Codec {
	jsonCodec := Codec{
		Encode: func(value base.Any) (base.Any, error) { return json.Marshal(value) },
		Decode: func(data base.Any, target base.Any) (base.Any, error) {
			bytes, err := toBytes(data)
			if err != nil {
				return nil, err
			}
			if target != nil {
				return target, json.Unmarshal(bytes, target)
			}
			var value base.Any
			err = json.Unmarshal(bytes, &value)
			return normalize(value), err
		},
	}
	return map[string]Codec{
		"json": jsonCodec,
		"text": {
			Encode: func(value base.Any) (base.Any, error) { return []byte(fmt.Sprint(value)), nil },
			Decode: func(data base.Any, _ base.Any) (base.Any, error) {
				bytes, err := toBytes(data)
				return string(bytes), err
			},
		},
		"base64": {
			Encode: func(value base.Any) (base.Any, error) {
				bytes, err := toBytes(value)
				if err != nil {
					return nil, err
				}
				return base64.StdEncoding.EncodeToString(bytes), nil
			},
			Decode: func(data base.Any, _ base.Any) (base.Any, error) {
				return base64.StdEncoding.DecodeString(fmt.Sprint(data))
			},
		},
	}
}

func toBytes(value base.Any) ([]byte, error) {
	switch item := value.(type) {
	case []byte:
		return item, nil
	case string:
		return []byte(item), nil
	default:
		return nil, fmt.Errorf("dubi: cannot decode %T as bytes", value)
	}
}

// normalize turns decoded JSON objects into Map, recursively.
func normalize(value any) any {
	switch item := value.(type) {
	case map[string]any:
		result := base.Map{}
		for key, value := range item {
			result[key] = normalize(value)
		}
		return result
	case []any:
		result := make([]any, len(item))
		for index, value := range item {
			result[index] = normalize(value)
		}
		return result
	default:
		return value
	}
}
