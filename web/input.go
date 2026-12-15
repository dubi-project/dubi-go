package web

import (
	"bytes"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	stdhttp "net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	dubi "github.com/dubi-project/dubi-go"
	. "github.com/dubi-project/dubi-go/base"
)

// requestFormValues decodes a JSON object, urlencoded or multipart body into
// result, which is cleared first and may be nil.
func requestFormValues(request *stdhttp.Request, result Map) (Map, map[string][]*multipart.FileHeader, error) {
	result = resetMap(result)
	if request.Body == nil || request.Body == stdhttp.NoBody || request.ContentLength == 0 || request.Method == stdhttp.MethodGet || request.Method == stdhttp.MethodHead {
		return result, nil, nil
	}
	files := map[string][]*multipart.FileHeader{}
	contentType := strings.ToLower(mediaType(request))
	if contentType == "application/json" || strings.HasSuffix(contentType, "+json") {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			return nil, nil, err
		}
		request.Body.Close()
		request.Body = io.NopCloser(bytes.NewReader(body))
		if len(bytes.TrimSpace(body)) == 0 {
			return result, files, nil
		}
		value, err := dubi.Decode("json", body, nil)
		if err != nil {
			return nil, nil, err
		}
		decoded, ok := value.(Map)
		if !ok {
			return nil, nil, fmt.Errorf("json request body must be an object")
		}
		return assignMap(result, decoded), files, nil
	}
	var err error
	switch contentType {
	case "application/x-www-form-urlencoded":
		err = request.ParseForm()
	case "multipart/form-data":
		err = request.ParseMultipartForm(32 << 20)
	default:
		return result, files, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if err := assignValues(result, request.PostForm); err != nil {
		return nil, nil, err
	}
	if request.MultipartForm != nil {
		for key, values := range request.MultipartForm.File {
			files[key] = append([]*multipart.FileHeader(nil), values...)
		}
	}
	return result, files, nil
}

// mediaType returns the request's media type without parameters.
func mediaType(request *stdhttp.Request) string {
	header := request.Header.Get("Content-Type")
	value, _, err := mime.ParseMediaType(header)
	if err != nil {
		value, _, _ = strings.Cut(header, ";")
		return strings.TrimSpace(value)
	}
	return value
}

var uriParameterPattern = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)(?:\.\.\.)?\}`)

type pathParameter struct {
	name    string
	segment int
	multi   bool
}

func compilePathParameters(uri string) []pathParameter {
	if !strings.Contains(uri, "{") {
		return nil
	}
	segments := strings.Split(strings.TrimPrefix(uri, "/"), "/")
	parameters := make([]pathParameter, 0, strings.Count(uri, "{"))
	pathIndex := 0
	for _, segment := range segments {
		matches := uriParameterPattern.FindStringSubmatch(segment)
		if len(matches) == 2 {
			multi := strings.HasSuffix(segment, "...}")
			parameters = append(parameters, pathParameter{
				name:    matches[1],
				segment: pathIndex,
				multi:   multi,
			})
			if !multi {
				pathIndex++
			}
			continue
		}
		if segment != "" {
			pathIndex++
		}
	}
	return parameters
}

// pathParamsInto applies wildcard values compiled during route registration.
// It mirrors ServeMux path values while avoiding a regular-expression scan of
// the route pattern on each request.
func pathParamsInto(params Map, request *stdhttp.Request, parameters []pathParameter) {
	if request == nil || request.URL == nil {
		return
	}
	path := request.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	path = strings.TrimPrefix(path, "/")
	cursor, segmentIndex := 0, 0
	for _, parameter := range parameters {
		for segmentIndex < parameter.segment && cursor <= len(path) {
			slash := strings.IndexByte(path[cursor:], '/')
			if slash < 0 {
				cursor = len(path) + 1
				break
			}
			cursor += slash + 1
			segmentIndex++
		}
		if cursor > len(path) {
			continue
		}
		var segment string
		if parameter.multi {
			segment = path[cursor:]
			cursor = len(path) + 1
		} else {
			slash := strings.IndexByte(path[cursor:], '/')
			if slash < 0 {
				segment = path[cursor:]
				cursor = len(path) + 1
			} else {
				segment = path[cursor : cursor+slash]
				cursor += slash + 1
			}
			segmentIndex++
		}
		value := unescapePathValue(segment)
		request.SetPathValue(parameter.name, value)
		if value != "" {
			params[parameter.name] = value
		}
	}
}

func unescapePathValue(value string) string {
	unescaped, err := url.PathUnescape(value)
	if err != nil {
		return value
	}
	return unescaped
}

func queryValuesInto(values Map, request *stdhttp.Request) error {
	if request.URL == nil || request.URL.RawQuery == "" {
		return nil
	}
	return assignValues(values, request.URL.Query())
}

const (
	// maxInputGaps bounds the array elements that no key of a query or form
	// fills, so x[1000000000]=1 cannot allocate the array it names.
	maxInputGaps = 1000
	// maxInputDepth bounds the parts of one key; nesting is recursive.
	maxInputDepth = 100
)

var (
	errInputIndex = fmt.Errorf("input arrays skip more than %d elements", maxInputGaps)
	errInputDepth = fmt.Errorf("input key has more than %d levels", maxInputDepth)
)

// assignValues adds decoded query or form values; a repeated key becomes a
// list.
func assignValues(target Map, source url.Values) error {
	input := inputAssigner{source: source, elements: maxInputGaps}
	for key, items := range source {
		tokens := inputPathTokens(key)
		if len(tokens) == 0 || len(items) == 0 {
			continue
		}
		if len(tokens) > maxInputDepth {
			return errInputDepth
		}
		var value any = items[0]
		if len(items) > 1 {
			value = slices.Clone(items)
		}
		input.assign(target, tokens, value)
		if input.exceeded {
			return errInputIndex
		}
	}
	return nil
}

// inputAssigner stores the values of source at nested keys. elements is how
// many array elements indexes may still create.
type inputAssigner struct {
	source   url.Values
	elements int
	counted  bool
	exceeded bool
}

// grow reports whether an index may create missing elements and its own.
func (a *inputAssigner) grow(missing int) bool {
	if missing >= a.elements && !a.counted {
		// A key fills at most one element per level, so an array without
		// gaps stays valid at any size and in any key order.
		a.counted = true
		for key := range a.source {
			a.elements += strings.Count(key, "[") + strings.Count(key, ".")
		}
	}
	if missing >= a.elements {
		a.exceeded = true
		return false
	}
	a.elements -= missing + 1
	return true
}

func inputPathTokens(key string) []string {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	tokens := make([]string, 0, 4)
	start := 0
	for index := 0; index < len(key); index++ {
		switch key[index] {
		case '.':
			if start < index {
				tokens = append(tokens, key[start:index])
			}
			start = index + 1
		case '[':
			if start < index {
				tokens = append(tokens, key[start:index])
			}
			end := strings.IndexByte(key[index+1:], ']')
			if end < 0 {
				return append(tokens, key[index:])
			}
			tokens = append(tokens, key[index+1:index+1+end])
			index += end + 1
			start = index + 1
		}
	}
	if start < len(key) {
		tokens = append(tokens, key[start:])
	}
	return tokens
}

// assign stores value at a path such as user.name, tags[] or
// users[0].id, creating Maps and arrays on the way.
func (a *inputAssigner) assign(target Map, tokens []string, value any) {
	key, rest := tokens[0], tokens[1:]
	if key == "" {
		return
	}
	if len(rest) == 0 || !isArrayToken(rest[0]) {
		target[key] = a.nest(target[key], rest, value)
		return
	}
	items, _ := target[key].([]any)
	if items == nil {
		items = []any{}
	}
	position, rest := rest[0], rest[1:]
	if position == "" {
		if len(rest) == 0 {
			items = appendInputArrayValue(items, value)
		} else {
			items = append(items, a.nest(nil, rest, value))
		}
	} else if index, err := strconv.Atoi(position); err == nil && index >= 0 {
		if missing := index - len(items); missing >= 0 {
			if !a.grow(missing) {
				return
			}
			items = append(items, make([]any, missing+1)...)
		}
		items[index] = a.nest(items[index], rest, value)
	}
	target[key] = items
}

// nest returns value, or current as a Map with value at the path rest.
func (a *inputAssigner) nest(current any, rest []string, value any) any {
	if len(rest) == 0 {
		return value
	}
	child, _ := current.(Map)
	if child == nil {
		child = Map{}
	}
	a.assign(child, rest, value)
	return child
}

func isArrayToken(token string) bool {
	if token == "" {
		return true
	}
	_, err := strconv.Atoi(token)
	return err == nil
}

func appendInputArrayValue(items []any, value any) []any {
	switch values := value.(type) {
	case []string:
		for _, item := range values {
			items = append(items, item)
		}
	case []any:
		items = append(items, values...)
	default:
		items = append(items, value)
	}
	return items
}
