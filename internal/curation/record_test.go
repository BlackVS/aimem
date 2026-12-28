package curation

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

func stamp(d time.Duration) string { return t0.Add(d).Format(time.RFC3339) }

func hour() *int64 { n := int64(3600); return &n }

func write(t *testing.T, root string, r Result, at time.Duration) {
	t.Helper()
	if err := WriteCurate(root, r, false, nil, t0.Add(at)); err != nil {
		t.Fatal(err)
	}
}

// What the record says after each pair of runs.
func TestNextRun(t *testing.T) {
	ok, idle, off := Result{Outcome: OK}, Result{Outcome: Idle}, Result{Outcome: Off, Class: NotConfigured}
	refused := Result{Outcome: Failed, Class: KeyRefused, Call: "completions", Status: 401, Waiting: 7}
	budget := Result{Outcome: Failed, Class: Budget, Window: "monthly"}
	partly := Result{Outcome: Partly, Class: Unreachable}
	unset := Result{Outcome: Failed, Class: NotConfigured}
	for _, c := range []struct {
		name          string
		runs          []Result // one an hour
		state, class  string
		mark          string
		success       string
		since         string
		noCall        bool
		lastEndedHour int
	}{
		{"a first run that read", []Result{ok}, OK, "", OK, stamp(0), "", false, 0},
		{"a first run with nothing to read", []Result{idle}, Idle, "", OK, "", "", false, 0},
		{"nothing to read after a success", []Result{ok, idle}, Idle, "", OK, stamp(0), "", false, 1},
		{"never configured", []Result{off, off}, Off, "", OK, "", "", false, 1},
		{"no longer configured", []Result{ok, off}, Failed, NotConfigured, Failed, stamp(0), stamp(time.Hour), false, 1},
		{"a refused key", []Result{ok, refused, refused}, Failed, KeyRefused, Failed, stamp(0), stamp(time.Hour), false, 2},
		{"nothing to read after a refusal", []Result{ok, refused, idle}, Failed, KeyRefused, Failed, stamp(0), stamp(time.Hour), true, 2},
		{"a refusal, nothing, a refusal", []Result{refused, idle, refused}, Failed, KeyRefused, Failed, "", stamp(0), false, 2},
		{"a recovered key", []Result{refused, ok}, OK, "", OK, stamp(time.Hour), "", false, 1},
		{"a recovered key after nothing to read", []Result{refused, idle, ok}, OK, "", OK, stamp(2 * time.Hour), "", false, 2},
		{"another failure keeps the first's time", []Result{refused, budget}, Failed, Budget, Failed, "", stamp(0), false, 1},
		{"partly is no success", []Result{partly}, Partly, Unreachable, Partly, "", stamp(0), false, 0},
		{"nothing to read after a partial run", []Result{partly, idle}, Partly, Unreachable, Partly, "", stamp(0), true, 1},
		{"configured again, with nothing to read", []Result{unset, idle}, Idle, "", OK, "", "", false, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			for i, r := range c.runs {
				write(t, root, r, time.Duration(i)*time.Hour)
			}
			v := Look(root, t0.Add(time.Duration(len(c.runs))*time.Hour), t0)
			e := v.Runs
			if e.State != c.state || e.Class != c.class || v.Mark != c.mark || e.LastSuccess != c.success ||
				e.FailingSince != c.since || e.NoCallSince != c.noCall || e.EndedAt != stamp(time.Duration(c.lastEndedHour)*time.Hour) {
				t.Fatalf("got %+v with the mark %q", e, v.Mark)
			}
		})
	}
}

func TestNoRecordIsNoFault(t *testing.T) {
	v := Look(t.TempDir(), t0, t0.Add(-1000*time.Hour))
	if v.Mark != OK || v.Runs.State != NoRun || v.Embeddings.State != NoRun {
		t.Fatalf("got %+v", v)
	}
}

// A run is overdue from the first second after three intervals, counted from
// the later of the last end and the start of the service.
func TestOverdue(t *testing.T) {
	const three = 3 * time.Hour
	for _, c := range []struct {
		name          string
		result        Result
		interval      *int64
		started, now  time.Duration
		overdue, fail bool
	}{
		{"three intervals to the second", Result{Outcome: OK}, hour(), -time.Hour, three, false, false},
		{"a second more", Result{Outcome: OK}, hour(), -time.Hour, three + time.Second, true, true},
		{"the service started later", Result{Outcome: OK}, hour(), time.Hour, three + time.Second, false, false},
		{"three intervals after that start", Result{Outcome: OK}, hour(), time.Hour, time.Hour + three + time.Second, true, true},
		{"no interval stated", Result{Outcome: OK}, nil, -time.Hour, 1000 * time.Hour, false, false},
		{"never configured", Result{Outcome: Off}, hour(), -time.Hour, 1000 * time.Hour, false, false},
		{"a failure stays one", Result{Outcome: Failed, Class: KeyRefused}, hour(), -time.Hour, three + time.Second, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			if err := WriteCurate(root, c.result, true, c.interval, t0); err != nil {
				t.Fatal(err)
			}
			v := Look(root, t0.Add(c.now), t0.Add(c.started))
			if v.Runs.Overdue != c.overdue || (v.Mark == Failed) != c.fail {
				t.Fatalf("got %+v with the mark %q", v.Runs, v.Mark)
			}
		})
	}
}

// A run by hand states no interval and keeps the schedule's; 0 takes it back.
func TestAStatedIntervalIsKept(t *testing.T) {
	root, zero := t.TempDir(), int64(0)
	for i, c := range []struct {
		interval *int64
		want     int64
	}{{nil, 0}, {hour(), 3600}, {nil, 3600}, {&zero, 0}, {nil, 0}} {
		if err := WriteCurate(root, Result{Outcome: OK}, false, c.interval, t0); err != nil {
			t.Fatal(err)
		}
		if got := Look(root, t0, t0).Runs.IntervalS; got != c.want {
			t.Fatalf("run %d: interval %d, want %d", i, got, c.want)
		}
	}
}

func TestParseInterval(t *testing.T) {
	for in, want := range map[string]int64{"3600": 3600, " 60 ": 60, "0": 0, "2678400": 2678400} {
		if n, err := ParseInterval(in); err != nil || n == nil || *n != want {
			t.Errorf("%q: %v %v", in, n, err)
		}
	}
	if n, err := ParseInterval(""); n != nil || err != nil {
		t.Errorf("empty: %v %v", n, err)
	}
	for _, in := range []string{"59", "-1", "2678401", "1h", "3600.0", "99999999999999999999", "$(id)"} {
		n, err := ParseInterval(in)
		if n != nil || err == nil || strings.Contains(err.Error(), in) && in != "59" && in != "-1" {
			t.Errorf("%q: %v %v", in, n, err)
		}
	}
}

// The embeddings follow the same rule by their own end, whatever curation
// does. Curation states the interval for both.
func TestEmbeddingsOverdue(t *testing.T) {
	const three = 3 * time.Hour
	ok, off := Result{Outcome: OK}, Result{Outcome: Off, Class: NotConfigured}
	for _, c := range []struct {
		name            string
		curate          Result
		interval        *int64
		curated         time.Duration
		embed           Result
		embedded        time.Duration
		started, now    time.Duration
		embeds, curates bool
	}{
		{"three intervals to the second", ok, hour(), three, ok, 0, -time.Hour, three, false, false},
		{"a second more, curation goes on", ok, hour(), three, ok, 0, -time.Hour, three + time.Second, true, false},
		{"the whole schedule stopped", ok, hour(), 0, ok, 0, -time.Hour, three + time.Second, true, true},
		{"the service started later", ok, hour(), 0, ok, 0, time.Hour, three + time.Second, false, false},
		{"an end in the future", ok, hour(), three, ok, 1000 * time.Hour, 0, three, false, false},
		{"an end in the future, a second more", ok, hour(), three, ok, 1000 * time.Hour, 0, three + time.Second, true, false},
		{"curation never configured", off, hour(), three, ok, 0, -time.Hour, three + time.Second, true, false},
		{"curation never configured, the schedule stopped", off, hour(), 0, ok, 0, -time.Hour, three + time.Second, true, false},
		{"no interval stated", ok, nil, three, ok, 0, -time.Hour, 1000 * time.Hour, false, false},
		{"embeddings without a key", ok, hour(), three, off, 0, -time.Hour, three + time.Second, false, false},
		{"nothing embedded yet", ok, hour(), three, Result{}, 0, -time.Hour, three + time.Second, false, false},
		{"a failure stays one", ok, hour(), three, Result{Outcome: Failed, Class: KeyRefused}, 0, -time.Hour, three + time.Second, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			if err := WriteCurate(root, c.curate, false, c.interval, t0.Add(c.curated)); err != nil {
				t.Fatal(err)
			}
			if c.embed.Outcome != "" {
				if err := WriteEmbed(root, c.embed, false, t0.Add(c.embedded)); err != nil {
					t.Fatal(err)
				}
			}
			v := Look(root, t0.Add(c.now), t0.Add(c.started))
			failed := c.embeds || c.curates || c.embed.Outcome == Failed
			if v.Embeddings.Overdue != c.embeds || v.Runs.Overdue != c.curates || (v.Mark == Failed) != failed {
				t.Fatalf("got %+v", v)
			}
		})
	}
}

// Embeddings that were switched off leave no entry to go stale, and a
// failure of theirs goes too.
func TestEmbeddingsEntry(t *testing.T) {
	root := t.TempDir()
	hours := time.Duration(0)
	look := func() View { return Look(root, t0.Add(hours*time.Hour), t0) }
	curated := func(off bool) View {
		t.Helper()
		hours++
		if err := WriteCurate(root, Result{Outcome: OK}, off, hour(), t0.Add(hours*time.Hour)); err != nil {
			t.Fatal(err)
		}
		return look()
	}
	embedded := func(r Result, off bool) View {
		t.Helper()
		if err := WriteEmbed(root, r, off, t0.Add(hours*time.Hour)); err != nil {
			t.Fatal(err)
		}
		return look()
	}
	noKey := Result{Outcome: Off, Class: NotConfigured}
	if v := curated(true); v.Embeddings.State != Off || v.Mark != OK {
		t.Fatalf("no embedding model was ever set: %+v", v)
	}
	if v := curated(false); v.Embeddings.State != NoRun || v.Mark != OK {
		t.Fatalf("a model is set and nothing was embedded yet: %+v", v)
	}
	if v := embedded(noKey, false); v.Embeddings.State != Off || v.Mark != OK {
		t.Fatalf("a first run without a key: %+v", v)
	}
	if v := curated(false); v.Embeddings.State != Off || v.Mark != OK {
		t.Fatalf("the next curation run: %+v", v)
	}
	if v := embedded(Result{Outcome: OK}, false); v.Embeddings.State != OK {
		t.Fatalf("the key was set: %+v", v)
	}
	if v := embedded(noKey, false); v.Embeddings.State != Failed || v.Embeddings.Class != NotConfigured || v.Mark != Failed {
		t.Fatalf("the key was taken away: %+v", v)
	}
	if v := embedded(Result{Outcome: Failed, Class: KeyRefused, Call: "embeddings", Status: 401}, false); v.Embeddings.State != Failed || v.Runs.State != OK || v.Mark != Failed {
		t.Fatalf("a refused embedding: %+v", v)
	}
	if v := curated(true); v.Embeddings.State != Off || v.Mark != OK {
		t.Fatalf("embeddings were switched off: %+v", v)
	}
	embedded(Result{Outcome: OK}, false)
	if v := embedded(noKey, true); v.Embeddings.State != Off || v.Mark != OK {
		t.Fatalf("a backfill by hand without a model: %+v", v)
	}
}

// Each state of the file that is no record reads as unreadable, says nothing
// of its content, and the next run writes a record in its place.
func TestARecordThatCannotBeRead(t *testing.T) {
	const secret = "sk-secret-9XYZ"
	good, _ := json.Marshal(Record{Version: 1, Curate: &Entry{EndedAt: stamp(0), Outcome: OK}})
	for _, c := range []struct {
		name, content string
		newer         bool
	}{
		{"empty", "", false},
		{"cut", string(good[:len(good)-5]), false},
		{"no JSON", secret, false},
		{"a list", "[]", false},
		{"no version", `{"curate":{"outcome":"ok"}}`, false},
		{"too large", `{"version":1,"x":"` + strings.Repeat("a", maxRecord) + `"}`, false},
		{"a newer version", `{"version":2,"curate":{"outcome":"` + secret + `"}}`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(Path(root), []byte(c.content), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Read(root)
			v := Look(root, t0, t0)
			if err == nil || strings.Contains(err.Error(), secret) || errors.Is(err, ErrNewer) != c.newer ||
				v.Runs.State != Unreadable || v.Runs.Newer != c.newer || v.Mark != Partly {
				t.Fatalf("error %v, view %+v", err, v)
			}
			write(t, root, Result{Outcome: OK}, 0)
			if v := Look(root, t0, t0); v.Runs.State != OK || v.Mark != OK {
				t.Fatalf("after the next run: %+v", v)
			}
		})
	}
	// The largest record that is read.
	root := t.TempDir()
	pad := `{"version":1,"x":""}`
	os.WriteFile(Path(root), []byte(`{"version":1,"x":"`+strings.Repeat("a", maxRecord-len(pad))+`"}`), 0o600)
	if _, err := Read(root); err != nil {
		t.Fatalf("a record of the largest size: %v", err)
	}
	// A directory in its place: the run is told, and nothing hangs.
	root = t.TempDir()
	if err := os.Mkdir(Path(root), 0o700); err != nil {
		t.Fatal(err)
	}
	if v := Look(root, t0, t0); v.Runs.State != Unreadable {
		t.Fatalf("a directory: %+v", v)
	}
	if err := WriteCurate(root, Result{Outcome: OK}, false, nil, t0); err == nil {
		t.Fatal("a directory in the record's place was replaced")
	}
	if left, _ := filepath.Glob(filepath.Join(root, "."+fileName+"-*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// Whatever stands in the fields of a record, the view gives only words of
// its lists, times and numbers.
func TestTheViewChecksEveryField(t *testing.T) {
	const bad = "<img src=x> sk-secret-9XYZ"
	raw, _ := json.Marshal(Record{Version: 1, Curate: &Entry{EndedAt: bad, Outcome: bad, Class: bad, Call: bad, Window: bad,
		Status: 7, Projects: -1, Read: -1, Failed: -1, Waiting: -1, FailingSince: bad, LastSuccess: bad, IntervalS: 1 << 60}})
	root := t.TempDir()
	if err := os.WriteFile(Path(root), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	v := Look(root, t0, t0)
	if want := (EntryView{State: Failed, Class: Other}); v.Runs != want || v.Mark != Failed {
		t.Fatalf("got %+v", v)
	}
}

// A clock that was set back leaves an end in the future. It is named, and it
// does not put off "overdue": that then counts from the service's start.
func TestAnEndInTheFuture(t *testing.T) {
	root := t.TempDir()
	if err := WriteCurate(root, Result{Outcome: OK}, true, hour(), t0.Add(1000*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if v := Look(root, t0, t0.Add(-time.Hour)); !v.Runs.ClockAhead || v.Runs.Overdue {
		t.Fatalf("got %+v", v.Runs)
	}
	if v := Look(root, t0, t0.Add(-3*time.Hour-time.Second)); !v.Runs.Overdue {
		t.Fatalf("got %+v", v.Runs)
	}
}

// Runs that end at once keep each other's entry and the last success.
func TestTwoRunsEndAtOnce(t *testing.T) {
	root := t.TempDir()
	write(t, root, Result{Outcome: OK}, 0)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := WriteCurate(root, Result{Outcome: Failed, Class: Budget}, false, nil, t0.Add(time.Hour)); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			if err := WriteEmbed(root, Result{Outcome: OK}, false, t0.Add(time.Hour)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	v := Look(root, t0.Add(time.Hour), t0)
	if v.Runs.State != Failed || v.Runs.LastSuccess != stamp(0) || v.Embeddings.State != OK {
		t.Fatalf("got %+v", v)
	}
	if fi, err := os.Stat(Path(root)); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", fi, err)
	}
}
