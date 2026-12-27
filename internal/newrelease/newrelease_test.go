package newrelease

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/server"
	"aimem/internal/store"
	"aimem/internal/upgrade"
)

var t0 = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

// place is a stub hub, forge or export server that counts its requests.
type place struct {
	*httptest.Server
	answer http.HandlerFunc
	paths  []string
	auth   []string
}

func newPlace(t *testing.T, tls bool, answer http.HandlerFunc) *place {
	t.Helper()
	p := &place{answer: answer}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.paths = append(p.paths, r.URL.Path)
		p.auth = append(p.auth, r.Header.Get("Authorization"))
		p.answer(w, r)
	})
	if tls {
		p.Server = httptest.NewTLSServer(h)
	} else {
		p.Server = httptest.NewServer(h)
	}
	t.Cleanup(p.Close)
	return p
}

func says(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) }
}

func status(v string) http.HandlerFunc {
	b, _ := json.Marshal(map[string]any{"status": "ok", "uptime_s": 5, "version": v})
	return says(string(b))
}

func forgeSays(v string) http.HandlerFunc {
	return says(fmt.Sprintf(`{"tag_name":%q,"draft":false,"prerelease":false}`, v))
}

// noForge is a release source that fails the test when it is asked.
func noForge(t *testing.T) upgrade.Source {
	p := newPlace(t, true, func(http.ResponseWriter, *http.Request) { t.Error("the forge was asked") })
	return upgrade.Source{Repo: "o/r", Web: p.URL, API: p.URL, Client: p.Client()}
}

func forge(p *place) upgrade.Source {
	return upgrade.Source{Repo: "o/r", Web: p.URL, API: p.URL, Client: p.Client()}
}

func setHubs(t *testing.T, root string, hubs map[string]string) {
	t.Helper()
	m := map[string]any{}
	for n, u := range hubs {
		m[n] = map[string]string{"url": u, "token": "SECRET-TOKEN"}
	}
	b, _ := json.Marshal(map[string]any{"hubs": m})
	write(t, filepath.Join(root, "hub.json"), string(b))
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func wakeAt(root string, rel upgrade.Source, now time.Time) {
	Checker{Root: root, Release: rel, Now: func() time.Time { return now }}.wake(context.Background())
}

func keep(t *testing.T, root string, m map[string]entry) {
	t.Helper()
	if err := save(root, m); err != nil {
		t.Fatal(err)
	}
}

func TestVersionShape(t *testing.T) {
	for _, v := range []string{"v0.34.0", "v0.0.0", "v99999.99999.99999"} {
		if _, ok := parse(v); !ok || len(v) > 18 {
			t.Errorf("%q refused", v)
		}
	}
	for _, v := range []string{"", "0.34.0", "V0.34.0", "v00.34.0", "v0.034.0", "v0.34.00", "v100000.0.0", "v0.0.100000",
		"v0.34", "v0.34.0.1", "v0.34.0-rc1", "v0.34.0+b", " v0.34.0", "v0.34.0 ", "v0.34.0\n", "\nv0.34.0", "v0.34.0\nx",
		"v0. 34.0", "v0.34.0\x00", "\x1b[31mv0.34.0", "v0.3\u0664.0", "v-1.0.0", "dev", "pr551-7d374bd2bd37"} {
		if _, ok := parse(v); ok {
			t.Errorf("%q accepted", v)
		}
	}
	a, _ := parse("v0.10.0")
	b, _ := parse("v0.9.9")
	if !newer(a, b) || newer(b, a) || newer(a, a) {
		t.Error("versions are not compared as numbers")
	}
}

// Every answer of a source, and whether it is kept.
func TestAnswers(t *testing.T) {
	big := func(n int) string {
		return `{"version":"v0.34.0","pad":"` + strings.Repeat("x", n-len(`{"version":"v0.34.0","pad":""}`)) + `"}`
	}
	for _, c := range []struct {
		name   string
		answer http.HandlerFunc
		want   string
	}{
		{"a version", status("v0.34.0"), "v0.34.0"},
		{"escaped spelling", says(`{"version":"\u00760.34.0"}`), "v0.34.0"},
		{"largest", says(big(4 << 10)), "v0.34.0"},
		{"too large", says(big(4<<10 + 1)), ""},
		{"source build", status("dev"), ""},
		{"line break", status("v0.34.0\nrun this"), ""},
		{"no version", says(`{"status":"ok"}`), ""},
		{"a number", says(`{"version":34}`), ""},
		{"null", says(`null`), ""},
		{"not JSON", says(`<html>`), ""},
		{"empty", says(``), ""},
		{"unauthorized, a hub before the public route", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"version":"v0.34.0"}`, http.StatusUnauthorized)
		}, ""},
		{"not found", http.NotFound, ""},
		{"redirect", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/status" {
				http.Redirect(w, r, "/other", http.StatusFound)
				return
			}
			status("v0.34.0")(w, r)
		}, ""},
		{"cut short", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "500")
			io.WriteString(w, `{"version":"v0.34.0"}`)
		}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			p := newPlace(t, false, c.answer)
			setHubs(t, root, map[string]string{"team": p.URL})
			wakeAt(root, noForge(t), t0)
			e, ok := load(root)[key("hub", p.URL)]
			if !ok || !e.AskedAt.Equal(t0) || e.Version != c.want || e.AnsweredAt.Equal(t0) != (c.want != "") {
				t.Fatalf("kept %+v (%v), want version %q", e, ok, c.want)
			}
			if !slices.Equal(p.paths, []string{"/v1/status"}) || p.auth[0] != "" {
				t.Fatalf("requests %v, authorization %q", p.paths, p.auth)
			}
			if got := Newer(root, noForge(t), "v0.33.0", t0); got != c.want {
				t.Fatalf("the reader got %q, want %q", got, c.want)
			}
		})
	}
}

// An unreachable hub is a failed attempt.
func TestUnreachable(t *testing.T) {
	root := t.TempDir()
	p := newPlace(t, false, status("v0.34.0"))
	setHubs(t, root, map[string]string{"team": p.URL})
	p.Close()
	wakeAt(root, noForge(t), t0)
	if e := load(root)[key("hub", p.URL)]; !e.AskedAt.Equal(t0) || !e.AnsweredAt.IsZero() || e.Version != "" {
		t.Fatalf("kept %+v", e)
	}
}

// The real gate of a hub answers the lookup without a token.
func TestRealHubAnswers(t *testing.T) {
	reg, err := store.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	was := server.Version
	server.Version = "v0.34.0"
	defer func() { server.Version = was }()
	srv := server.New(reg, slog.New(slog.DiscardHandler))
	defer srv.Close()
	hub := httptest.NewServer(srv.TCPHandler("the-token", nil))
	defer hub.Close()
	root := t.TempDir()
	setHubs(t, root, map[string]string{"team": hub.URL})
	wakeAt(root, noForge(t), t0)
	if got := Newer(root, noForge(t), "v0.33.0", t0); got != "v0.34.0" {
		t.Fatalf("got %q", got)
	}
}

// Who is asked.
func TestSources(t *testing.T) {
	hub := newPlace(t, false, status("v0.40.0"))
	fp := newPlace(t, true, forgeSays("v0.50.0"))
	base := t.TempDir()
	write(t, filepath.Join(base, "MANIFEST"), "aiforge-export 1\naimem v0.60.0\n")
	exp := forge(fp)
	exp.Base = base
	for _, c := range []struct {
		name, hubs  string // hub.json; "" for none
		rel         upgrade.Source
		want        string
		hubN, forge int
	}{
		{"no hub list", "", forge(fp), "v0.50.0", 0, 1},
		{"an empty hub list", `{"hubs":{}}`, forge(fp), "v0.50.0", 0, 1},
		{"the last hub removed", `{}`, forge(fp), "v0.50.0", 0, 1},
		{"a hub", `{"hubs":{"team":{"url":"` + hub.URL + `/"}}}`, forge(fp), "v0.40.0", 1, 0},
		{"a hub in the older form", `{"url":"` + hub.URL + `","token":"t"}`, forge(fp), "v0.40.0", 1, 0},
		{"an export beside a hub", `{"hubs":{"team":{"url":"` + hub.URL + `"}}}`, exp, "v0.60.0", 0, 0},
		{"a broken hub list", `{"hubs":`, forge(fp), "", 0, 0},
		{"a hub without a url", `{"hubs":{"team":{}}}`, forge(fp), "", 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			hub.paths, fp.paths = nil, nil
			root := t.TempDir()
			if c.hubs != "" {
				write(t, filepath.Join(root, "hub.json"), c.hubs)
			}
			wakeAt(root, c.rel, t0)
			if got := Newer(root, c.rel, "v0.33.0", t0); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
			if len(hub.paths) != c.hubN || len(fp.paths) != c.forge {
				t.Errorf("hub %v, forge %v", hub.paths, fp.paths)
			}
		})
	}
}

// With several hubs the highest version counts, whichever hub states it,
// and a hub that fails does not hide the others.
func TestSeveralHubs(t *testing.T) {
	root := t.TempDir()
	a := newPlace(t, false, status("v0.34.0"))
	b := newPlace(t, false, status("v0.100.0"))
	c := newPlace(t, false, http.NotFound)
	setHubs(t, root, map[string]string{"a": a.URL, "b": b.URL, "c": c.URL})
	wakeAt(root, noForge(t), t0)
	if got := Newer(root, noForge(t), "v0.33.0", t0); got != "v0.100.0" {
		t.Fatalf("got %q", got)
	}
	// The higher answer grows too old; the lower one is asked again.
	m := load(root)
	old := m[key("hub", b.URL)]
	old.AnsweredAt = t0.Add(-maxAge - time.Second)
	m[key("hub", b.URL)] = old
	keep(t, root, m)
	if got := Newer(root, noForge(t), "v0.33.0", t0); got != "v0.34.0" {
		t.Fatalf("with the higher answer too old: %q", got)
	}
	// A hub removed from the list is not read, and leaves the file.
	setHubs(t, root, map[string]string{"b": b.URL, "c": c.URL})
	if got := Newer(root, noForge(t), "v0.33.0", t0); got != "" {
		t.Fatalf("a removed hub's answer: %q", got)
	}
	wakeAt(root, noForge(t), t0.Add(afterAnswer))
	if m := load(root); len(m) != 2 {
		t.Fatalf("kept %v", m)
	}
}

// Where the parts of a configured address go: the kept file, the request's
// path and query, and its headers, whether the source answers or not.
func TestAddressParts(t *testing.T) {
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("me:SECRET"))
	for _, c := range []struct {
		name, scheme, user, rest string
		export                   bool
		want, auth               string // the request's target, "" for no request
		kept                     int
	}{
		{"hub", "http", "", "", false, "/v1/status", "", 1},
		{"hub, trailing slash", "http", "", "/", false, "/v1/status", "", 1},
		{"hub, path", "http", "", "/a%2Fb/", false, "/a%2Fb/v1/status", "", 1},
		{"hub, user name", "http", "me:SECRET@", "", false, "/v1/status", "", 1},
		{"hub, query", "http", "", "?sig=SECRET", false, "/v1/status", "", 1},
		{"hub, query after a slash", "http", "", "/?sig=SECRET", false, "/v1/status", "", 1},
		{"hub, empty query", "http", "", "/?", false, "/v1/status", "", 1},
		{"hub, fragment", "http", "", "/#SECRET", false, "/v1/status", "", 1},
		{"hub, all of them", "http", "me:SECRET@", "/p/?sig=SECRET#SECRET", false, "/p/v1/status", "", 1},
		{"hub, another scheme", "ftp", "me:SECRET@", "", false, "", "", 1},
		{"hub, no scheme", "", "", "", false, "", "", 1},
		{"hub, does not parse", "http", "me:SECRET@", "/%zz", false, "", "", 1},
		{"export", "https", "", "", true, "/MANIFEST", "", 1},
		{"export, path", "https", "", "/x/", true, "/x/MANIFEST", "", 1},
		{"export, user name", "https", "me:SECRET@", "/x", true, "/x/MANIFEST", basic, 1},
		{"export, query", "https", "", "/?sig=SECRET", true, "", "", 0},
		{"export, empty query", "https", "", "/?", true, "", "", 0},
		{"export, fragment", "https", "", "/#SECRET", true, "", "", 0},
		{"export, does not parse", "https", "me:SECRET@", "/%zz", true, "", "", 1},
	} {
		for _, answers := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, answers %v", c.name, answers), func(t *testing.T) {
				root, rel := t.TempDir(), noForge(t)
				var got []string
				p := newPlace(t, c.export, func(w http.ResponseWriter, r *http.Request) {
					got = append(got, r.RequestURI)
					if h := fmt.Sprint(r.Header); c.auth == "" && len(r.Header["Authorization"]) > 0 || strings.Contains(h, "SECRET") {
						t.Errorf("headers %s", h)
					}
					switch {
					case !answers:
						http.NotFound(w, r)
					case c.export:
						io.WriteString(w, "aiforge-export 1\naimem v0.34.0\n")
					default:
						status("v0.34.0")(w, r)
					}
				})
				_, host, _ := strings.Cut(p.URL, "://")
				address := c.scheme + "://" + c.user + host + c.rest
				if c.scheme == "" {
					address = host
				}
				if c.export {
					rel = forge(p)
					rel.Base = address
				} else {
					setHubs(t, root, map[string]string{"team": address})
				}
				wakeAt(root, rel, t0)
				var want []string
				newest := ""
				if c.want != "" {
					want = []string{c.want}
					if answers {
						newest = "v0.34.0"
					}
				}
				if !slices.Equal(got, want) || len(got) == 1 && p.auth[0] != c.auth {
					t.Errorf("requests %q, Authorization %q; want %q, %q", got, p.auth, want, c.auth)
				}
				if v := Newer(root, rel, "v0.33.0", t0); v != newest {
					t.Errorf("shown %q, want %q", v, newest)
				}
				b, _ := os.ReadFile(filepath.Join(root, fileName))
				if strings.Contains(string(b), "SECRET") || strings.Contains(string(b), "127.0.0.1") || len(load(root)) != c.kept {
					t.Errorf("kept %s", b)
				}
			})
		}
	}
	// In the path of a directory both characters are ordinary.
	dir := filepath.Join(t.TempDir(), "a#b")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "MANIFEST"), "aiforge-export 1\naimem v0.34.0\n")
	rel, state := noForge(t), t.TempDir()
	rel.Base = dir
	if wakeAt(state, rel, t0); Newer(state, rel, "v0.33.0", t0) != "v0.34.0" {
		t.Errorf("a directory with # in its name: kept %v", load(state))
	}
	// A port alone is this machine.
	local := newPlace(t, false, status("v0.34.0"))
	root := t.TempDir()
	setHubs(t, root, map[string]string{"team": "http://" + local.URL[strings.LastIndex(local.URL, ":"):]})
	if wakeAt(root, noForge(t), t0); len(local.paths) != 1 {
		t.Errorf("a port alone: requests %v", local.paths)
	}
	// A hub's address without a host.
	root = t.TempDir()
	setHubs(t, root, map[string]string{"team": "http:///x"})
	if wakeAt(root, noForge(t), t0); len(load(root)) != 1 || Newer(root, noForge(t), "v0.33.0", t0) != "" {
		t.Errorf("no host: kept %v", load(root))
	}
}

// The TLS trust of each kind of hub entry is the one the lookup uses.
func TestHubTrust(t *testing.T) {
	p := newPlace(t, true, status("v0.34.0"))
	ca := filepath.Join(t.TempDir(), "ca.pem")
	write(t, ca, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: p.Certificate().Raw})))
	sum := sha256.Sum256(p.Certificate().RawSubjectPublicKeyInfo)
	pin := "sha256-" + base64.StdEncoding.EncodeToString(sum[:])
	for _, c := range []struct {
		name string
		h    adapter.HubConfig
		want string
	}{
		{"its pin", adapter.HubConfig{Pin: pin}, "v0.34.0"},
		{"another pin", adapter.HubConfig{Pin: "sha256-" + base64.StdEncoding.EncodeToString(make([]byte, 32))}, ""},
		{"its CA", adapter.HubConfig{CAFile: ca}, "v0.34.0"},
		{"a CA file that is missing", adapter.HubConfig{CAFile: ca + "x"}, ""},
		{"the system's roots", adapter.HubConfig{}, ""},
		{"insecure", adapter.HubConfig{Insecure: true}, "v0.34.0"},
	} {
		root := t.TempDir()
		c.h.URL, c.h.Token = p.URL, "t"
		if err := adapter.SaveHubs(root, map[string]*adapter.HubConfig{"team": &c.h}, "team"); err != nil {
			t.Fatal(err)
		}
		p.paths = nil
		wakeAt(root, noForge(t), t0)
		if got := Newer(root, noForge(t), "v0.33.0", t0); got != c.want || (len(p.paths) == 1) != (c.want != "") {
			t.Errorf("%s: %q, requests %v", c.name, got, p.paths)
		}
	}
}

// A hub and an export at one address are two sources: neither uses the
// other's answer or its timer.
func TestHubAndExportAtOneAddress(t *testing.T) {
	for _, exportFirst := range []bool{false, true} {
		root := t.TempDir()
		p := newPlace(t, true, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/MANIFEST" {
				io.WriteString(w, "aiforge-export 1\naimem v0.50.0\n")
				return
			}
			status("v0.40.0")(w, r)
		})
		write(t, filepath.Join(root, "hub.json"), `{"hubs":{"team":{"url":"`+p.URL+`","insecure":true}}}`)
		hub, export := noForge(t), forge(p)
		export.Base = p.URL
		first, second, want := hub, export, "v0.50.0"
		if exportFirst {
			first, second, want = export, hub, "v0.40.0"
		}
		wakeAt(root, first, t0)
		if got := Newer(root, second, "v0.33.0", t0); got != "" {
			t.Errorf("export first %v: the other source's answer %q is shown", exportFirst, got)
		}
		wakeAt(root, second, t0)
		if got := Newer(root, second, "v0.33.0", t0); got != want || len(p.paths) != 2 {
			t.Errorf("export first %v: got %q, want %q; requests %v", exportFirst, got, want, p.paths)
		}
	}
}

// An entry of a source that is not configured is no answer. It leaves the
// file at the next save, not at a wake where nothing is due.
func TestEntryNoLongerConfigured(t *testing.T) {
	root := t.TempDir()
	p := newPlace(t, false, status("v0.34.0"))
	setHubs(t, root, map[string]string{"team": p.URL})
	keep(t, root, map[string]entry{
		key("hub", p.URL): {AskedAt: t0, AnsweredAt: t0, Version: "v0.33.0"},
		p.URL:             {AskedAt: t0, AnsweredAt: t0, Version: "v0.90.0"},
	})
	for _, c := range []struct {
		after          time.Duration
		kept, requests int
		want           string
	}{
		{afterAnswer - time.Second, 2, 0, ""},
		{afterAnswer, 1, 1, "v0.34.0"},
	} {
		at := t0.Add(c.after)
		wakeAt(root, noForge(t), at)
		if got := Newer(root, noForge(t), "v0.33.0", at); got != c.want || len(load(root)) != c.kept || len(p.paths) != c.requests {
			t.Errorf("after %v: shown %q, kept %v, requests %v", c.after, got, load(root), p.paths)
		}
	}
}

// The clock was set back and the next attempt fails: a configured source
// keeps its earlier answer.
func TestAnswerKeptAfterClockChange(t *testing.T) {
	root := t.TempDir()
	p := newPlace(t, false, http.NotFound)
	setHubs(t, root, map[string]string{"team": p.URL})
	keep(t, root, map[string]entry{key("hub", p.URL): {AskedAt: t0.Add(time.Hour), AnsweredAt: t0.Add(-24 * time.Hour), Version: "v0.34.0"}})
	wakeAt(root, noForge(t), t0)
	if got := Newer(root, noForge(t), "v0.33.0", t0); got != "v0.34.0" || len(p.paths) != 1 {
		t.Fatalf("got %q after %d requests: %v", got, len(p.paths), load(root))
	}
}

// One hub listed under two spellings of its address is asked for each.
func TestTwoSpellingsOfOneHub(t *testing.T) {
	root := t.TempDir()
	p := newPlace(t, false, status("v0.34.0"))
	setHubs(t, root, map[string]string{"a": p.URL, "b": p.URL + "/"})
	wakeAt(root, noForge(t), t0)
	wakeAt(root, noForge(t), t0.Add(time.Hour))
	if len(load(root)) != 2 || !slices.Equal(p.paths, []string{"/v1/status", "/v1/status"}) {
		t.Fatalf("kept %v, requests %v", load(root), p.paths)
	}
}

// Two hub names with exactly one address are one source: a failed attempt
// under one name is not repeated under the other before six hours.
func TestTwoNamesOfOneHub(t *testing.T) {
	root := t.TempDir()
	p := newPlace(t, false, http.NotFound)
	setHubs(t, root, map[string]string{"a": p.URL, "b": p.URL})
	for _, c := range []struct {
		after    time.Duration
		requests int
	}{{0, 1}, {6*time.Hour - time.Second, 1}, {6 * time.Hour, 2}} {
		wakeAt(root, noForge(t), t0.Add(c.after))
		if len(load(root)) != 1 || len(p.paths) != c.requests {
			t.Errorf("after %v: kept %v, requests %v, want %d", c.after, load(root), p.paths, c.requests)
		}
	}
}

// When a source is asked again, with both sides of each edge.
func TestDue(t *testing.T) {
	answered := entry{AskedAt: t0, AnsweredAt: t0, Version: "v0.33.0"}
	failed := entry{AskedAt: t0, AnsweredAt: t0.Add(-afterAnswer), Version: "v0.33.0"}
	never := entry{AskedAt: t0}
	for _, c := range []struct {
		name  string
		e     *entry
		after time.Duration
		want  bool
	}{
		{"no entry", nil, 0, true},
		{"answered, at once", &answered, 0, false},
		{"answered, before 24 h", &answered, 24*time.Hour - time.Second, false},
		{"answered, at 24 h", &answered, 24 * time.Hour, true},
		{"failed, before 6 h", &failed, 6*time.Hour - time.Second, false},
		{"failed, at 6 h", &failed, 6 * time.Hour, true},
		{"never answered, before 6 h", &never, 6*time.Hour - time.Second, false},
		{"never answered, at 6 h", &never, 6 * time.Hour, true},
		{"the clock was set back", &answered, -time.Second, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			p := newPlace(t, false, status("v0.34.0"))
			setHubs(t, root, map[string]string{"team": p.URL})
			if c.e != nil {
				keep(t, root, map[string]entry{key("hub", p.URL): *c.e})
			}
			wakeAt(root, noForge(t), t0.Add(c.after)) // a new Checker: a restart inside the day
			if got := len(p.paths) == 1; got != c.want {
				t.Fatalf("asked %v, want %v", got, c.want)
			}
		})
	}
}

// A clock set forward and back between wakes costs one request for each
// change, and the lookup goes on.
func TestClockChanges(t *testing.T) {
	root := t.TempDir()
	p := newPlace(t, false, status("v0.34.0"))
	setHubs(t, root, map[string]string{"team": p.URL})
	for i, s := range []struct {
		at   time.Time
		want int
	}{
		{t0, 1},
		{t0.Add(time.Hour), 1},
		{t0.AddDate(1, 0, 0), 2}, // forward a year
		{t0.AddDate(1, 0, 0).Add(time.Hour), 2},
		{t0.Add(3 * time.Hour), 3}, // and back
		{t0.Add(4 * time.Hour), 3},
		{t0.Add(27 * time.Hour), 4},
	} {
		wakeAt(root, noForge(t), s.at)
		if len(p.paths) != s.want {
			t.Fatalf("step %d: %d requests, want %d", i, len(p.paths), s.want)
		}
	}
	if got := Newer(root, noForge(t), "v0.33.0", t0.Add(27*time.Hour)); got != "v0.34.0" {
		t.Fatalf("got %q", got)
	}
}

// The attempt is on disk before the request, and without it there is none.
func TestAttemptKeptFirst(t *testing.T) {
	root := t.TempDir()
	var seen entry
	var p *place
	p = newPlace(t, false, func(w http.ResponseWriter, r *http.Request) {
		seen = load(root)[key("hub", p.URL)]
		status("v0.34.0")(w, r)
	})
	setHubs(t, root, map[string]string{"team": p.URL})
	wakeAt(root, noForge(t), t0)
	if !seen.AskedAt.Equal(t0) || !seen.AnsweredAt.IsZero() {
		t.Fatalf("during the request the file held %+v", seen)
	}

	root = t.TempDir()
	setHubs(t, root, map[string]string{"team": p.URL})
	if err := os.MkdirAll(filepath.Join(root, fileName, "in the way"), 0o700); err != nil {
		t.Fatal(err)
	}
	p.paths = nil
	wakeAt(root, noForge(t), t0)
	if len(p.paths) != 0 {
		t.Fatal("asked although the attempt could not be kept")
	}
}

// A failed attempt keeps the earlier answer; a hub rolled back replaces it.
func TestLaterAnswers(t *testing.T) {
	root := t.TempDir()
	p := newPlace(t, false, status("v0.34.0"))
	setHubs(t, root, map[string]string{"team": p.URL})
	wakeAt(root, noForge(t), t0)
	p.answer = http.NotFound
	wakeAt(root, noForge(t), t0.Add(24*time.Hour))
	if e := load(root)[key("hub", p.URL)]; e.Version != "v0.34.0" || !e.AnsweredAt.Equal(t0) || !e.AskedAt.Equal(t0.Add(24*time.Hour)) {
		t.Fatalf("after a failure: %+v", e)
	}
	p.answer = status("v0.32.0")
	wakeAt(root, noForge(t), t0.Add(30*time.Hour))
	if e := load(root)[key("hub", p.URL)]; e.Version != "v0.32.0" {
		t.Fatalf("after a rollback: %+v", e)
	}
}

// The reader's table.
func TestNewer(t *testing.T) {
	const hub = "https://hub.example"
	at := func(age time.Duration, v string) string {
		b, _ := json.Marshal(kept{fileFormat, map[string]entry{key("hub", hub): {AskedAt: t0.Add(-age), AnsweredAt: t0.Add(-age), Version: v}}})
		return string(b)
	}
	week := 7 * 24 * time.Hour
	for _, c := range []struct{ name, file, running, want string }{
		{"no file", "", "v0.33.0", ""},
		{"newer", at(0, "v0.34.0"), "v0.33.0", "v0.34.0"},
		{"equal: right after the upgrade", at(0, "v0.34.0"), "v0.34.0", ""},
		{"older", at(0, "v0.34.0"), "v0.35.0", ""},
		{"at 7 days", at(week, "v0.34.0"), "v0.33.0", "v0.34.0"},
		{"past 7 days", at(week+time.Second, "v0.34.0"), "v0.33.0", ""},
		{"answered in the future", at(-time.Second, "v0.34.0"), "v0.33.0", ""},
		{"another source", strings.Replace(at(0, "v0.34.0"), key("hub", hub), key("hub", "https://other.example"), 1), "v0.33.0", ""},
		{"never answered", `{"format":1,"sources":{"` + key("hub", hub) + `":{"asked_at":"2026-12-26T12:00:00Z"}}}`, "v0.33.0", ""},
		{"not a time", `{"format":1,"sources":{"` + key("hub", hub) + `":{"asked_at":"x","answered_at":"x","version":"v0.34.0"}}}`, "v0.33.0", ""},
		{"not a version", at(0, "v0.34.0\nrun this"), "v0.33.0", ""},
		{"another format", strings.Replace(at(0, "v0.34.0"), `"format":1`, `"format":2`, 1), "v0.33.0", ""},
		{"not JSON", "{", "v0.33.0", ""},
		{"empty", " ", "v0.33.0", ""},
		{"largest", at(0, "v0.34.0") + strings.Repeat(" ", 64<<10-len(at(0, "v0.34.0"))), "v0.33.0", "v0.34.0"},
		{"too large", at(0, "v0.34.0") + strings.Repeat(" ", 64<<10+1-len(at(0, "v0.34.0"))), "v0.33.0", ""},
		{"a source build", at(0, "v0.34.0"), "dev", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			setHubs(t, root, map[string]string{"team": hub})
			if c.file != "" {
				write(t, filepath.Join(root, fileName), c.file)
			}
			if got := Newer(root, noForge(t), c.running, t0); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

// Run waits ten minutes, then an hour each time, and ends with its wait.
func TestRun(t *testing.T) {
	root := t.TempDir()
	p := newPlace(t, false, status("v0.34.0"))
	setHubs(t, root, map[string]string{"team": p.URL})
	now := t0
	var waits []time.Duration
	Checker{Root: root, Release: noForge(t), Now: func() time.Time { return now }}.Run(context.Background(),
		func(_ context.Context, d time.Duration) bool {
			waits = append(waits, d)
			now = now.Add(d)
			return len(waits) <= 48
		})
	if waits[0] != 10*time.Minute || waits[1] != time.Hour || waits[48] != time.Hour {
		t.Fatalf("waits %v", waits)
	}
	if len(p.paths) != 2 {
		t.Fatalf("%d requests in two days, want 2", len(p.paths))
	}
}

// The end of the service ends a request that hangs, and no other follows.
func TestEndDuringARequest(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hang := func(_ http.ResponseWriter, r *http.Request) { cancel(); <-r.Context().Done() }
	a, b := newPlace(t, false, hang), newPlace(t, false, hang)
	setHubs(t, root, map[string]string{"a": a.URL, "b": b.URL})
	Checker{Root: root, Release: noForge(t), Now: func() time.Time { return t0 }}.wake(ctx)
	if n := len(a.paths) + len(b.paths); n != 1 {
		t.Fatalf("%d requests", n)
	}
	if m := load(root); len(m) != 1 {
		t.Fatalf("the source that was not asked has an attempt: %v", m)
	}
	if Wait(ctx, time.Hour) {
		t.Fatal("Wait goes on after the end")
	}
}

// installedClient makes a client's installation in an empty home and
// returns the home and the installed binary.
func installedClient(t *testing.T) (home, self string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", home)
	t.Setenv("AIMEM_BIN_DIR", filepath.Join(home, "bin"))
	t.Setenv("AIMEM_HTTP_LISTEN", "")
	t.Setenv(Switch, "")
	self = upgrade.InstalledPath(runtime.GOOS)
	if err := os.MkdirAll(filepath.Dir(self), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, self, "installed")
	return home, self
}

// A source build whose version is exactly a release tag is treated as that
// release. Any suffix after the tag makes it a source build that neither
// asks nor tells.
func TestSourceBuildAtAReleaseTag(t *testing.T) {
	_, self := installedClient(t)
	const tag = "v0.33.0"
	if !Applies(tag, self) {
		t.Errorf("a build at the tag %s does not apply", tag)
	}
	for _, suffix := range []string{"-3-g0a1b2c3", "-dirty", "-3-g0a1b2c3-dirty", "-rc1", "+local", ".1", " ", "\n"} {
		if Applies(tag+suffix, self) {
			t.Errorf("a build with the version %q applies", tag+suffix)
		}
	}
}

// Where the lookup and the notice do not apply.
func TestApplies(t *testing.T) {
	home, self := installedClient(t)
	other := filepath.Join(home, "other")
	write(t, other, "a build")
	check := func(name, version, self string, want bool) {
		t.Helper()
		if got := Applies(version, self); got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	check("the installed client", "v0.33.0", self, true)
	for _, v := range []string{"dev", "0a1b2c3"} {
		check("a source build "+v, v, self, false)
	}
	check("another binary", "v0.33.0", other, false)
	for v, want := range map[string]bool{"1": true, "0": false, "off": false, "true": false, " ": false} {
		t.Setenv(Switch, v)
		check("switch "+v, "v0.33.0", self, want)
	}
	t.Setenv(Switch, "")
	t.Setenv("AIMEM_HTTP_LISTEN", ":8440")
	check("a hub", "v0.33.0", self, false)
	t.Setenv("AIMEM_HTTP_LISTEN", "")
	if runtime.GOOS != "windows" {
		marker := filepath.Join(home, ".local", "sbin", "curate-all.sh")
		if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
			t.Fatal(err)
		}
		write(t, marker, "")
		check("a hub's installation", "v0.33.0", self, false)
	}
}
