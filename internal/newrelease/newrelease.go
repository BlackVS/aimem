// Package newrelease tells a client that a newer aimem release is out. The
// local service asks for the newest version in the background, about once a
// day (Checker), and keeps the answer in the state root; a session's start
// and `aimem version` read the kept answer (Newer) and make no request.
//
// Who is asked: the aiforge export that AIMEM_BASE names; else every
// configured hub, for the version it runs; else, with no hub configured,
// the public forge. Every failure is silent.
package newrelease

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/upgrade"
)

const (
	// Switch turns the lookup and the notice off with any value other
	// than empty or 1.
	Switch = "AIMEM_UPDATE_NOTICE"

	fileName   = "newest-release.json"
	fileFormat = 1
	maxFile    = 64 << 10
	maxStatus  = 4 << 10 // a hub's /v1/status

	firstWake    = 10 * time.Minute // after the service's start
	everyWake    = time.Hour
	afterAnswer  = 24 * time.Hour
	afterFailure = 6 * time.Hour
	askTimeout   = 10 * time.Second
	// maxAge ends the notice when nothing confirms it any more: the
	// service no longer runs, or its source no longer answers.
	maxAge = 7 * 24 * time.Hour
)

// Applies reports whether this binary asks and tells at all: a release
// that `aimem upgrade` can upgrade, with the switch on. A source build
// counts as a release only when its version is exactly a release tag. self
// is the running binary.
func Applies(version, self string) bool {
	if v := os.Getenv(Switch); v != "" && v != "1" {
		return false
	}
	if _, ok := parse(version); !ok {
		return false
	}
	return os.Getenv("AIMEM_HTTP_LISTEN") == "" && upgrade.Upgradable(self)
}

// versionRE is the whole form of a version that is compared and printed:
// at most 18 bytes, no leading zeros.
var versionRE = regexp.MustCompile(`^v(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})$`)

func parse(s string) ([3]int, bool) {
	m := versionRE.FindStringSubmatch(s)
	if m == nil {
		return [3]int{}, false
	}
	var v [3]int
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1]) // at most five digits
	}
	return v, true
}

func newer(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}

// source is one place that states a version. Its answer is kept under key.
type source struct {
	key string
	ask func(context.Context) (string, error)
}

// key names a source in the kept file by its kind and a digest of its
// address: an address can hold a credential, and a hub and an export can
// share one.
func key(kind, address string) string {
	d := sha256.Sum256([]byte(address))
	return kind + ":" + hex.EncodeToString(d[:])
}

// sources are the places this machine asks. A hub list that cannot be read
// is not "no hub", so nothing is asked then. Nor is an export whose address
// has a query or a fragment: the file's name would not land in the path.
func sources(root string, rel upgrade.Source) []source {
	if rel.Base != "" {
		if strings.HasPrefix(rel.Base, "https://") && strings.ContainsAny(rel.Base, "?#") {
			return nil
		}
		return []source{{key("export", rel.Base), rel.Newest}}
	}
	hubs, _, err := adapter.LoadHubsStrict(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if len(hubs) == 0 {
		return []source{{key("forge", rel.Web+"/"+rel.Repo), rel.Newest}}
	}
	var out []source
	for _, h := range hubs {
		out = append(out, source{key("hub", h.URL), func(ctx context.Context) (string, error) {
			return askHub(ctx, h)
		}})
	}
	return out
}

// askHub reads the version a hub runs from its public status route, so
// neither the token nor a credential in the hub's address is sent.
func askHub(ctx context.Context, h *adapter.HubConfig) (string, error) {
	u, err := url.Parse(h.URL)
	if err != nil {
		return "", err
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(u.String(), "/")+"/v1/status", nil)
	if err != nil {
		return "", err
	}
	c := h.Client(askTimeout)
	defer c.CloseIdleConnections()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New(resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxStatus+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxStatus {
		return "", errors.New("status answer too large")
	}
	var st struct {
		Version string `json:"version"`
	}
	err = json.Unmarshal(b, &st)
	return st.Version, err
}

// kept is the file's content: per source key, what is known.
type kept struct {
	Format  int              `json:"format"`
	Sources map[string]entry `json:"sources"`
}

// entry is one source's last attempt and last answer. The two times are
// equal when the last attempt was answered.
type entry struct {
	AskedAt    time.Time `json:"asked_at"`
	AnsweredAt time.Time `json:"answered_at,omitzero"`
	Version    string    `json:"version,omitempty"`
}

// due reports whether the source is asked at now. An attempt in the future
// (the clock was set back since) does not hold the next one off.
func (e entry) due(now time.Time) bool {
	wait := afterFailure
	if e.AnsweredAt.Equal(e.AskedAt) {
		wait = afterAnswer
	}
	since := now.Sub(e.AskedAt)
	return since < 0 || since >= wait
}

// load reads the kept answers; a file that is missing or cannot be used is
// no answers.
func load(root string) map[string]entry {
	f, err := os.Open(filepath.Join(root, fileName))
	if err != nil {
		return nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil || len(b) > maxFile {
		return nil
	}
	var k kept
	if json.Unmarshal(b, &k) != nil || k.Format != fileFormat {
		return nil
	}
	return k.Sources
}

func save(root string, m map[string]entry) error {
	b, err := json.Marshal(kept{fileFormat, m})
	if err != nil {
		return err
	}
	if len(b) > maxFile {
		return errors.New("too many sources to keep")
	}
	p := filepath.Join(root, fileName)
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(p+".tmp", p); err != nil {
		os.Remove(p + ".tmp")
		return err
	}
	return nil
}

// Checker is the service's side: it asks and keeps.
type Checker struct {
	Root    string
	Release upgrade.Source
	Now     func() time.Time
}

// Run wakes ten minutes after the start and then every hour, and asks the
// sources that are due, until ctx ends. wait blocks for a duration and
// reports whether to go on.
func (c Checker) Run(ctx context.Context, wait func(context.Context, time.Duration) bool) {
	for d := firstWake; wait(ctx, d); d = everyWake {
		c.wake(ctx)
	}
}

// Wait is the real wait for Run.
func Wait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// wake asks each source that is due. The attempt is kept before the
// request, so a service that restarts or crashes does not ask again; when
// it cannot be kept, nothing is asked.
func (c Checker) wake(ctx context.Context) {
	srcs := sources(c.Root, c.Release)
	known := map[string]entry{}
	for k, e := range load(c.Root) {
		// A source not configured here can be that of a second service on this
		// state root, so its entry stays while its last attempt is fresh.
		configured := slices.ContainsFunc(srcs, func(s source) bool { return s.key == k })
		if age := c.Now().Sub(e.AskedAt); configured || age >= 0 && age <= maxAge {
			known[k] = e
		}
	}
	for _, s := range srcs {
		now := c.Now().UTC().Round(0)
		e, asked := known[s.key]
		if ctx.Err() != nil || asked && !e.due(now) {
			continue
		}
		e.AskedAt = now
		known[s.key] = e
		if save(c.Root, known) != nil {
			return
		}
		actx, cancel := context.WithTimeout(ctx, askTimeout)
		v, err := s.ask(actx)
		cancel()
		if _, ok := parse(v); err != nil || !ok {
			continue
		}
		known[s.key] = entry{AskedAt: now, AnsweredAt: now, Version: v}
		_ = save(c.Root, known) // a lost answer is asked for again after afterFailure
	}
}

// Newer is the readers' side: the highest version among the kept answers
// of the sources configured now, when it is newer than running and at most
// maxAge old; else "". It makes no request.
func Newer(root string, rel upgrade.Source, running string, now time.Time) string {
	best, ok := parse(running)
	if !ok {
		return ""
	}
	out := ""
	answers := load(root)
	for _, s := range sources(root, rel) {
		e := answers[s.key]
		age := now.Sub(e.AnsweredAt)
		v, ok := parse(e.Version)
		if ok && age >= 0 && age <= maxAge && newer(v, best) {
			best, out = v, e.Version
		}
	}
	return out
}
