package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A client that ends its request while the hub is about to commit it: the
// hub sees the end of the connection or of the stream, and nothing of the
// call stands.
func TestAHubCallWhoseConnectionHasEnded(t *testing.T) {
	for _, c := range []struct {
		name, path string
		body       func(handle string) string
	}{
		{"claim again", "/v1/hub/names/w2/claim", func(string) string { return `{"key":"` + hubNameKey + `","session":"s-w2"}` }},
		{"take-over", "/v1/hub/names/w2/claim", func(string) string { return `{"key":"` + hubNameKey + `","session":"other","take_over":true}` }},
		{"release", "/v1/hub/names/w2/release", func(string) string { return `{"key":"` + hubNameKey + `","session":"s-w2"}` }},
		{"fetch", "/v1/hub/messages/deliver", func(h string) string { return agentBody("w2", h, `"fetch_key":"late","point":"prompt"`) }},
		{"find", "/v1/hub/messages/find", func(h string) string { return agentBody("w2", h, `"message":"hub:c1#1"`) }},
	} {
		for _, wire := range []string{"HTTP/1.1", "HTTP/1.1 in chunks", "HTTP/2.0"} {
			t.Run(c.name+" over "+wire, func(t *testing.T) {
				g := newHubRig(t)
				h := g.hubTalk(t)
				type ended struct {
					proto string
					done  <-chan struct{}
				}
				came := make(chan ended, 1)
				next := g.s.TCPHandler(g.env, nil)
				srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					came <- ended{r.Proto, r.Context().Done()}
					next.ServeHTTP(w, r)
				}))
				srv.EnableHTTP2 = wire == "HTTP/2.0"
				srv.StartTLS()
				defer srv.Close()

				ctx, giveUp := context.WithCancel(context.Background())
				defer giveUp()
				db, _ := g.s.hubNameStore(httptest.NewRecorder(), false)
				asked := false
				db.FaultForTests(func(at string) error {
					if at == "asked" {
						asked = true
						giveUp()
						e := <-came
						if !strings.HasPrefix(wire, e.proto) {
							t.Errorf("the request came over %s", e.proto)
						}
						<-e.done
					}
					return nil
				})
				before := g.mustDo(t, "GET", "/v1/hub/names/w2", g.env, "", 200)
				req, err := http.NewRequestWithContext(ctx, "POST", srv.URL+c.path, strings.NewReader(c.body(h["w2"])))
				if err != nil {
					t.Fatal(err)
				}
				if wire == "HTTP/1.1 in chunks" {
					req.Body, req.ContentLength = io.NopCloser(req.Body), -1
				}
				req.Header.Set("Authorization", "Bearer "+g.alice)
				if resp, err := srv.Client().Do(req); err == nil {
					resp.Body.Close()
					t.Fatalf("an answer came: %d", resp.StatusCode)
				}
				srv.Close() // waits for the handler
				db.FaultForTests(nil)
				if !asked {
					t.Fatal("the call did not come to its last check")
				}
				if after := g.mustDo(t, "GET", "/v1/hub/names/w2", g.env, "", 200); string(after) != string(before) {
					t.Fatalf("before: %s\nafter: %s", before, after)
				}
				got := g.mustDo(t, "POST", "/v1/hub/messages/deliver", g.alice, agentBody("w2", h["w2"], `"fetch_key":"next","point":"prompt"`), 200)
				if !strings.Contains(string(got), hubSecretText) {
					t.Fatalf("the message is gone: %s", got)
				}
			})
		}
	}
}
