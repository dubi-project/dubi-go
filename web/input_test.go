package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	. "github.com/dubi-project/dubi-go/base"
)

func TestInputLimits(t *testing.T) {
	server := newServerState(Config{Options: defaultOptions()}, nil)
	if err := server.register(map[string]Router{
		"a": {Uri: "/a", Action: func(ctx *Context) { ctx.Text("ok") }},
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	var sparse strings.Builder
	for i := range 500 {
		fmt.Fprintf(&sparse, "a%d[900]=1&", i)
	}
	for name, test := range map[string]struct {
		input string
		code  int
	}{
		"largest gap":       {"x[1000]=1", http.StatusOK},
		"gap too large":     {"x[1001]=1", http.StatusBadRequest},
		"huge index":        {"x[9223372036854775807]=1", http.StatusBadRequest},
		"many sparse":       {strings.TrimSuffix(sparse.String(), "&"), http.StatusBadRequest},
		"nested sparse":     {"x[900].y[900]=1", http.StatusBadRequest},
		"deepest key":       {strings.Repeat("a.", maxInputDepth-1) + "a=1", http.StatusOK},
		"key too deep":      {strings.Repeat("a.", maxInputDepth) + "a=1", http.StatusBadRequest},
		"key fatally deep":  {strings.Repeat("a.", 5<<20-10) + "a=1", http.StatusBadRequest},
		"brackets too deep": {"a" + strings.Repeat("[]", maxInputDepth) + "=1", http.StatusBadRequest},
	} {
		form := httptest.NewRequest(http.MethodPost, "/a", strings.NewReader(test.input))
		form.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		query := httptest.NewRequest(http.MethodGet, "/a", nil)
		query.URL.RawQuery = test.input
		for kind, request := range map[string]*http.Request{"form": form, "query": query} {
			recorder := httptest.NewRecorder()
			server.serveHTTP(recorder, request)
			if recorder.Code != test.code {
				t.Errorf("%s in %s: status = %d, want %d", name, kind, recorder.Code, test.code)
			}
		}
	}
}

// Keys arrive in random order; an array without gaps is never too large.
func TestInputAcceptsLongDenseArrays(t *testing.T) {
	const rows = 5000
	source, want := url.Values{}, make([]any, rows)
	for i := range rows {
		source.Set(fmt.Sprintf("rows[%d].tags[0]", i), fmt.Sprint(i))
		want[i] = Map{"tags": []any{fmt.Sprint(i)}}
	}
	target := Map{}
	if err := assignValues(target, source); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(target["rows"], want) {
		t.Fatal("rows differ from the input")
	}
}
