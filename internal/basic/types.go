package basic

import (
	"reflect"

	base "github.com/dubi-project/dubi-go/base"
)

// Registration types: each value registered with dubi.Register names its
// scope, and Foundation exempts it from Profile filtering.

// Type describes a named value type used by Mapping.
type Type struct {
	Name  string
	Desc  string
	Alias []string
	Valid func(base.Any, base.Var) bool
	Value func(base.Any, base.Var) base.Any
}

// Types groups named type definitions for bulk registration.
type Types map[string]Type

func (items Types) Registrations() map[string]any { return Entries(items) }

// Entries returns a catalog's items as individual registrations.
func Entries[T any](items map[string]T) map[string]any {
	entries := make(map[string]any, len(items))
	for name, value := range items {
		entries[name] = value
	}
	return entries
}

// Status is the internal code assigned to one result status key.
type Status int

func (Status) Scope() string    { return "basic:status" }
func (Status) Foundation() bool { return true }

// Statuses is the status key to internal code catalog.
type Statuses map[string]Status

func (Statuses) Scope() string                       { return "basic:status" }
func (Statuses) Foundation() bool                    { return true }
func (items Statuses) Registrations() map[string]any { return Entries(items) }

func (Type) Scope() string    { return "basic:type" }
func (Type) Foundation() bool { return true }

// Language contains a language's accepted request tags and translated text.
type Language struct {
	Name    string
	Desc    string
	Accepts []string
	Strings base.Map
}

func (Language) Scope() string    { return "basic:language" }
func (Language) Foundation() bool { return true }

// Mime maps a file extension to one or more MIME values.
type Mime []string

func (Mime) Scope() string    { return "basic:mime" }
func (Mime) Foundation() bool { return true }

// Mimes groups extensions with their MIME types for bulk registration.
type Mimes map[string]string

// Registrations expands the catalog into individual Mime registrations.
func (m Mimes) Registrations() map[string]any {
	entries := make(map[string]any, len(m))
	for ext, value := range m {
		entries[ext] = Mime{value}
	}
	return entries
}

// Regular is a set of alternative regular expressions for a named pattern.
type Regular []string

func (Regular) Scope() string    { return "basic:regular" }
func (Regular) Foundation() bool { return true }

// Regulars groups named regular expressions for bulk registration.
type Regulars map[string]Regular

func (items Regulars) Registrations() map[string]any { return Entries(items) }

// Deref turns a pointer registration (*T) into its value (T); a nil pointer
// becomes nil. Modules accept both forms.
func Deref(value any) any {
	if v := reflect.ValueOf(value); v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		return v.Elem().Interface()
	}
	return value
}
