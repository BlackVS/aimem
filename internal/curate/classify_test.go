package curate

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	for _, c := range []struct {
		name   string
		status int
		body   string
		class  string
		want   int
	}{
		{"a refused key", 401, `{"error":{"message":"bad key ` + secret + `"}}`, "key_refused", 401},
		{"a refused key without JSON", 401, secret, "key_refused", 401},
		{"a forbidden key", 403, `{"error":{"message":"no"}}`, "key_refused", 403},
		{"a block page", 403, "<html>" + secret, "provider_error", 403},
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
	} {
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
