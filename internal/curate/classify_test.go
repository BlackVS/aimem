package curate

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"aimem/internal/embed"
	"aimem/internal/llmrate"
)

// The class of each answer a provider can give, for both clients.
func TestClassify(t *testing.T) {
	reset := ladder(t) // a block widens the spacing of the next call
	t.Cleanup(func() { // the refusals recorded here are not the next test's
		llmrate.Succeeded(llmrate.CallCompletions)
		llmrate.Succeeded(llmrate.CallEmbeddings)
	})
	const secret = "sk-secret-9XYZ"
	type answer struct {
		name   string
		status int
		body   string
		class  string // empty for a success
		want   int
	}
	const good = `"choices":[{"message":{"content":"[]"}}],"data":[{"index":0,"embedding":[1]}]`
	answers := []answer{
		{"a refused key", 401, `{"error":{"message":"bad key ` + secret + `"}}`, "key_refused", 401},
		{"a refused key without JSON", 401, secret, "key_refused", 401},
		{"a forbidden key", 403, `{"error":{"message":"no"}}`, "key_refused", 403},
		{"a block page", 403, "<html>" + secret, "provider_error", 403},
		{"a block page under 200", 200, "<html>" + secret, "provider_error", 200},
		{"no credit", 402, secret, "no_credit", 402},
		{"no quota", 429, `{"error":{"type":"insufficient_quota","message":"` + secret + `"}}`, "no_credit", 429},
		{"a type that goes on", 400, `{"error":{"type":"insufficient ` + secret + strings.Repeat("x", 5000) + `"}}`, "no_credit", 400},
		{"a rate block", 429, `{"error":{"message":"slow down"}}`, "provider_error", 429},
		{"a server error", 503, "line one\nline two", "provider_error", 503},
		{"an unknown model", 404, `{"error":{"message":"no such model"}}`, "provider_error", 404},
		{"an error of another form", 404, `{"detail":"Not Found ` + secret + `"}`, "provider_error", 404},
		{"an answer without content", 200, `{"detail":"` + secret + `"}`, "other", 0},
		{"an error without JSON", 400, secret, "provider_error", 400},
		{"an answer that is no JSON", 200, "well", "other", 0},
		{"JSON that is no object", 200, "[]", "other", 0},
		{"a good answer", 200, `{` + good + `}`, "", 0},
		{"a good answer under 201", 201, `{` + good + `}`, "", 0},
		{"no error beside a good answer", 200, `{"error":null,` + good + `}`, "", 0},
		{"no error and no content", 200, `{"error":null}`, "other", 0},
		{"a good body under 401", 401, `{` + good + `}`, "key_refused", 401},
		{"a good body under 402", 402, `{` + good + `}`, "no_credit", 402},
		{"a good body under 403", 403, `{` + good + `}`, "provider_error", 403},
		{"a good body under 429", 429, `{` + good + `}`, "provider_error", 429},
		{"no quota as a string", 429, `{"error":"insufficient_quota"}`, "no_credit", 429},
		{"an error that names a refusal under 200", 200, `{"error":{"type":"insufficient_quota"}}`, "provider_error", 200},
	}
	// Outside 2xx the body decides nothing: here it reads like a good answer.
	for _, status := range []int{300, 304, 400, 404, 500} {
		answers = append(answers, answer{fmt.Sprint("a good body under ", status), status, `{` + good + `}`, "provider_error", status},
			answer{fmt.Sprint("a good body without an error under ", status), status, `{"error":null,` + good + `}`, "provider_error", status})
	}
	// Under 2xx an error field of any type is the provider's error.
	for _, e := range []string{`{"message":"no such model"}`, `{}`, `{"message":7}`, `"` + secret + `"`, `""`, `false`, `7`, `["x"]`} {
		for _, status := range []int{200, 201} {
			answers = append(answers, answer{fmt.Sprintf("error %s under %d", e, status), status, `{"error":` + e + `}`, "provider_error", status},
				answer{fmt.Sprintf("error %s beside a good answer under %d", e, status), status, `{"error":` + e + `,` + good + `}`, "provider_error", status})
		}
	}
	// Every member that the decoder reads as the error counts, in any order:
	// a null hides nothing.
	const failed = `{"message":"failed"}`
	for _, members := range []string{
		`"error":` + failed + `,"Error":null`,
		`"Error":null,"error":` + failed,
		`"error":` + failed + `,"error":null`,
		`"error":null,"error":` + failed,
		`"ERROR":` + failed,
		`"ERROR":` + failed + `,"error":null`,
		`"err\u006fr":` + failed + `,"error":null`,
		`"error":null,"Error":` + failed + `,"ERROR":null`,
		`"error":"failed","Error":null`,
	} {
		for _, status := range []int{200, 201} {
			answers = append(answers, answer{fmt.Sprintf("%s beside a good answer under %d", members, status), status, `{` + members + `,` + good + `}`, "provider_error", status},
				answer{fmt.Sprintf("a good answer before %s under %d", members, status), status, `{` + good + `,` + members + `}`, "provider_error", status})
		}
	}
	answers = append(answers, answer{"two errors that are null", 200, `{"error":null,"Error":null,` + good + `}`, "", 0})
	for _, c := range answers {
		t.Run(c.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.status)
				fmt.Fprint(w, c.body)
			}))
			defer ts.Close()
			reset()
			_, _, err := (&OpenAIExtractor{BaseURL: ts.URL, APIKey: secret, Model: "m"}).Complete("x")
			reset()
			_, _, eerr := (&embed.Client{BaseURL: ts.URL, APIKey: secret, Model: "m"}).Embed([]string{"x"})
			for call, err := range map[string]error{"completions": err, "embeddings": eerr} {
				if c.class == "" || err == nil {
					if c.class != "" || err != nil {
						t.Errorf("%s: %v, want the class %q", call, err, c.class)
					}
					continue
				}
				class, gotCall, status, window := Classify(fmt.Errorf("wrapped: %w", err))
				wantCall := ""
				if c.class == "key_refused" || c.class == "no_credit" {
					wantCall = call
				}
				if class != c.class || status != c.want || gotCall != wantCall || window != "" {
					t.Errorf("%s: %q %q %d %q for %v", call, class, gotCall, status, window, err)
				}
			}
		})
	}
	// The checks of an embeddings answer for two inputs: one item for each, an
	// index inside them, and a vector of numbers for each.
	for _, body := range []string{
		`{}`,
		`{"data":[]}`,
		`{"data":[{"index":0,"embedding":[1]}]}`,
		`{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":[2]},{"index":1,"embedding":[3]}]}`,
		`{"data":[{"index":0,"embedding":[1]},{"index":2,"embedding":[2]}]}`,
		`{"data":[{"index":-1,"embedding":[1]},{"index":1,"embedding":[2]}]}`,
		`{"data":[{"index":0,"embedding":[1]},{"index":1}]}`,
		`{"data":[{"index":0},{"index":1,"embedding":[1]}]}`,
		`{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":null}]}`,
		`{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":[]}]}`,
		`{"data":[{"index":0,"embedding":[1]},{"index":1,"error":{"message":"failed"}}]}`,
		`{"data":[{"index":0,"embedding":[1]},{"index":0,"embedding":[2]}]}`,
		`{"data":[{},{}]}`,
		`{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":[null]}]}`,
		`{"data":[{"index":0,"embedding":[null,null]},{"index":1,"embedding":[1,2]}]}`,
		`{"data":[{"index":0,"embedding":[1,2,3]},{"index":1,"embedding":[1,null,3]}]}`,
		`{"data":[{"index":0,"embedding":[1]},{"index":1,"embedding":["1"]}]}`,
	} {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }))
		reset()
		vecs, _, err := (&embed.Client{BaseURL: ts.URL, Model: "m"}).Embed([]string{"x", "y"})
		ts.Close()
		if err == nil {
			t.Errorf("%s: %v", body, vecs)
		} else if class, _, status, _ := Classify(err); class != "other" || status != 0 {
			t.Errorf("%s: %q %d for %v", body, class, status, err)
		}
	}
	// 0 is a number, and a set dimension is checked.
	for _, c := range []struct {
		vector string
		dim    int
		want   []float32
	}{{"[0]", 0, []float32{0}}, {"[0,0]", 0, []float32{0, 0}}, {"[1,-2.5,3]", 3, []float32{1, -2.5, 3}}, {"[1,2]", 3, nil}, {"[1,2,3,4]", 3, nil}} {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"data":[{"index":0,"embedding":%s}]}`, c.vector)
		}))
		reset()
		vecs, _, err := (&embed.Client{BaseURL: ts.URL, Model: "m", Dim: c.dim}).Embed([]string{"x"})
		ts.Close()
		if c.want != nil && (err != nil || len(vecs) != 1 || !slices.Equal(vecs[0], c.want)) {
			t.Errorf("%s with the dimension %d: %v, %v", c.vector, c.dim, vecs, err)
		}
		if c.want == nil {
			if class, _, status, _ := Classify(err); err == nil || class != "other" || status != 0 {
				t.Errorf("%s with the dimension %d: %v, %v", c.vector, c.dim, vecs, err)
			}
		}
	}
	reset()
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	selfSigned := httptest.NewTLSServer(http.NotFoundHandler())
	defer selfSigned.Close()
	for _, base := range []string{closed.URL, selfSigned.URL, strings.Replace(closed.URL, "http://", "http://user:"+secret+"@", 1)} {
		_, _, err := (&OpenAIExtractor{BaseURL: base, Model: "m"}).Complete("x")
		if class, _, status, _ := Classify(err); class != "unreachable" || status != 0 {
			t.Errorf("%s: %q %d for %v", base, class, status, err)
		}
	}
	for want, err := range map[string]error{
		"budget":          &BudgetError{Window: "monthly", Global: true},
		"budget_unpriced": &BudgetError{Window: "monthly", Global: true, Unpriced: true},
		"project_budget":  &BudgetError{Window: "monthly"},
		"unreachable":     fmt.Errorf("claude -p timed out: %w", context.DeadlineExceeded),
		"provider_error":  llmrate.Answered(0, "usage limit"),
		"other":           fmt.Errorf("the store is broken"),
	} {
		class, _, _, window := Classify(err)
		if class != want || strings.Contains(want, "budget") != (window == "monthly") {
			t.Errorf("%v: %q %q, want %q", err, class, window, want)
		}
	}
	if _, _, err := (&OpenAIExtractor{BaseURL: "http://bad host", Model: "m"}).Complete("x"); err == nil {
		t.Error("an address that does not parse was asked")
	} else if class, _, _, _ := Classify(err); class != "other" {
		t.Errorf("an address that does not parse: %q", class)
	}
}

// A readable answer narrows a widened spacing, a provider's error as well as
// a success; one that cannot be read, a refusal and a block do not.
func TestOnlyAReadableAnswerNarrowsTheSpacing(t *testing.T) {
	reset := ladder(t)
	t.Cleanup(func() {
		llmrate.Succeeded(llmrate.CallCompletions)
		llmrate.Succeeded(llmrate.CallEmbeddings)
	})
	for _, c := range []struct {
		status  int
		body    string
		narrows bool
	}{
		{200, `{"choices":[{"message":{"content":"[]"}}],"data":[{"index":0,"embedding":[1]}]}`, true},
		{200, `{"error":{"message":"no such model"}}`, true},
		{404, `{"detail":"Not Found"}`, true},
		{404, "Not Found", false},
		{200, `{"error":"no such model"}`, false},
		{401, `{"detail":"no"}`, false},
	} {
		for call, ask := range map[string]func(string) error{
			"completions": func(url string) error {
				_, _, err := (&OpenAIExtractor{BaseURL: url, Model: "m"}).Complete("x")
				return err
			},
			"embeddings": func(url string) error {
				_, _, err := (&embed.Client{BaseURL: url, Model: "m"}).Embed([]string{"x"})
				return err
			},
		} {
			reset()
			before := 0.0
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				llmrate.Penalize("a block met by another call")
				before = llmrate.Status()["penalty_s"].(float64)
				w.WriteHeader(c.status)
				fmt.Fprint(w, c.body)
			}))
			err := ask(ts.URL)
			ts.Close()
			if after := llmrate.Status()["penalty_s"].(float64); (after < before) != c.narrows {
				t.Errorf("%s, HTTP %d %s: the penalty went from %v to %v (%v)", call, c.status, c.body, before, after, err)
			}
		}
	}
}
