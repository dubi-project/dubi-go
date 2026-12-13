// Package basic keeps the basic catalogs: value types for mapping, status
// codes, languages and their texts, MIME types and named regular
// expressions.
package basic

import (
	"fmt"
	"regexp"
	"strings"
	"sync"

	base "github.com/dubi-project/dubi-go/base"
)

// catalog holds statuses defined at package initialization (Result); every
// Registry starts from it.
var catalog = struct {
	sync.RWMutex
	statuses map[string]Status
	texts    map[string]string
}{
	statuses: make(map[string]Status),
	texts:    make(map[string]string),
}

// Registry is one process's basic catalogs.
type Registry struct {
	types     map[string]Type
	statuses  map[string]Status
	languages map[string]Language
	mimes     map[string][]string
	regulars  map[string][]string
	patterns  map[string][]*regexp.Regexp
}

// New returns a Registry with the built-in types, MIME types and the
// defined statuses.
func New() *Registry {
	r := &Registry{}
	r.Reset()
	return r
}

// Reset drops everything registered, keeping built-ins and defined statuses.
func (r *Registry) Reset() {
	r.types = builtinTypes()
	r.statuses = make(map[string]Status)
	r.languages = make(map[string]Language)
	r.mimes = builtinMimes()
	r.regulars = make(map[string][]string)
	r.patterns = make(map[string][]*regexp.Regexp)
	catalog.RLock()
	defer catalog.RUnlock()
	for name, code := range catalog.statuses {
		r.statuses[name] = code
	}
	for name, text := range catalog.texts {
		r.setDefaultText(name, text)
	}
}

// RegisterType adds a type under name and its aliases, case-insensitive.
func (r *Registry) RegisterType(name string, item Type) {
	if item.Name == "" {
		item.Name = name
	}
	for _, key := range append([]string{name}, item.Alias...) {
		if key = strings.ToLower(strings.TrimSpace(key)); key != "" {
			r.types[key] = item
		}
	}
}

// Type returns a type by lower-case name.
func (r *Registry) Type(name string) (Type, bool) {
	item, ok := r.types[name]
	return item, ok
}

// RegisterLanguage adds a language.
func (r *Registry) RegisterLanguage(name string, item Language) { r.languages[name] = item }

// RegisterMime sets the MIME types of an extension.
func (r *Registry) RegisterMime(ext string, values []string) {
	r.mimes[ext] = append([]string(nil), values...)
}

// RegisterRegular sets the expressions of a named pattern. Compile checks
// and compiles them.
func (r *Registry) RegisterRegular(name string, expressions []string) {
	r.regulars[name] = append([]string(nil), expressions...)
}

// RegisterStatus sets the code of a status key.
func (r *Registry) RegisterStatus(key string, code Status) { r.statuses[key] = code }

// DefineStatus records a status and its default text for every Registry,
// this one included.
func (r *Registry) DefineStatus(key string, code Status, text string) {
	if key = strings.TrimSpace(key); key == "" {
		return
	}
	name := strings.ReplaceAll(key, ".", "_")
	catalog.Lock()
	catalog.statuses[key] = code
	if text != "" {
		catalog.texts[name] = text
	}
	catalog.Unlock()
	r.statuses[key] = code
	if text != "" {
		r.setDefaultText(name, text)
	}
}

func (r *Registry) setDefaultText(name, text string) {
	language := r.languages["default"]
	if language.Strings == nil {
		language.Name = "default"
		language.Strings = base.Map{}
	}
	language.Strings[name] = text
	r.languages["default"] = language
}

// Compile compiles the registered regular expressions.
func (r *Registry) Compile() error {
	patterns := make(map[string][]*regexp.Regexp, len(r.regulars))
	for name, expressions := range r.regulars {
		for _, expression := range expressions {
			compiled, err := regexp.Compile(expression)
			if err != nil {
				return fmt.Errorf("regular %q: %w", name, err)
			}
			patterns[name] = append(patterns[name], compiled)
		}
	}
	r.patterns = patterns
	return nil
}

// Mimetype returns the MIME type of an extension; a value with "/" is
// returned as is.
func (r *Registry) Mimetype(ext string, defaults ...string) string {
	if strings.Contains(ext, "/") {
		return ext
	}
	key := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if values := r.mimes[key]; len(values) > 0 {
		return values[0]
	}
	if values := r.mimes["*"]; len(values) > 0 {
		return values[0]
	}
	if len(defaults) > 0 {
		return defaults[0]
	}
	return "application/octet-stream"
}

// Expressions returns a copy of a named pattern's expressions, or defaults.
func (r *Registry) Expressions(name string, defaults ...string) []string {
	if expressions, ok := r.regulars[name]; ok {
		return append([]string(nil), expressions...)
	}
	return append([]string(nil), defaults...)
}

// Match reports whether any compiled expression of name matches value.
func (r *Registry) Match(name, value string) bool {
	for _, expression := range r.patterns[name] {
		if expression.MatchString(value) {
			return true
		}
	}
	return false
}

// StatusCode returns the code of a status key, or the default, or -1.
func (r *Registry) StatusCode(key string, defaults ...int) int {
	if code, ok := r.statuses[key]; ok {
		return int(code)
	}
	if len(defaults) > 0 {
		return defaults[0]
	}
	return -1
}

// Languages returns detached copies of the registered languages.
func (r *Registry) Languages() map[string]Language {
	result := make(map[string]Language, len(r.languages))
	for name, language := range r.languages {
		language.Accepts = append([]string(nil), language.Accepts...)
		language.Strings = language.Strings.Clone()
		result[name] = language
	}
	return result
}

// DetectLanguage selects the first registered language accepted by an
// Accept-Language header.
func (r *Registry) DetectLanguage(header string, fallback ...string) string {
	if strings.TrimSpace(header) != "" {
		for _, part := range strings.Split(header, ",") {
			part = strings.TrimSpace(strings.SplitN(part, ";", 2)[0])
			if part == "" {
				continue
			}
			for name, language := range r.languages {
				if strings.EqualFold(name, part) {
					return name
				}
				for _, accepted := range language.Accepts {
					if strings.EqualFold(accepted, part) || strings.HasPrefix(strings.ToLower(part), strings.ToLower(accepted)+"-") {
						return name
					}
				}
			}
		}
	}
	if len(fallback) > 0 {
		return fallback[0]
	}
	return ""
}

// Text resolves a translation key in language, falling back to the default
// language only when language is not registered.
func (r *Registry) Text(language, key string, args ...base.Any) string {
	key = strings.ReplaceAll(key, ".", "_")
	text := key
	config, ok := r.languages[language]
	if !ok {
		config, ok = r.languages["default"]
	}
	if ok {
		if value, exists := config.Strings[key].(string); exists {
			text = value
		}
	}
	if len(args) > 0 && strings.Contains(text, "%") {
		return fmt.Sprintf(text, args...)
	}
	return text
}

// builtinTypes names the types mapping converts itself.
func builtinTypes() map[string]Type {
	return map[string]Type{
		"any": {}, "string": {}, "text": {}, "bool": {}, "boolean": {},
		"int": {}, "int8": {}, "int16": {}, "int32": {}, "int64": {},
		"uint": {}, "uint8": {}, "uint16": {}, "uint32": {}, "uint64": {},
		"float": {}, "float32": {}, "float64": {}, "json": {},
	}
}

func builtinMimes() map[string][]string {
	return map[string][]string{
		"json": {"application/json"}, "html": {"text/html; charset=utf-8"},
		"txt": {"text/plain; charset=utf-8"}, "js": {"application/javascript"},
		"css": {"text/css"}, "xml": {"application/xml"},
	}
}
