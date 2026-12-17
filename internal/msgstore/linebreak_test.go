package msgstore

import (
	"slices"
	"testing"
)

// Every character a reader may break a line at is one break, CRLF one, and
// a one-line field refuses each of them.
func TestLineBreaks(t *testing.T) {
	got := SplitLines("a\nb\r\nc\rd\ve\ff\u0085g h i\u001cj\u001ek\u001bl\tm")
	if want := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l\tm"}; !slices.Equal(got, want) {
		t.Fatalf("SplitLines = %q, want %q", got, want)
	}
	if got := SplitLines("one"); !slices.Equal(got, []string{"one"}) {
		t.Fatalf("SplitLines(one) = %q", got)
	}
	if got := SplitLines("end\r\n"); !slices.Equal(got, []string{"end", ""}) {
		t.Fatalf("SplitLines(end CRLF) = %q", got)
	}
	for _, br := range []string{"\n", "\r", "\v", "\f", "\u0085", " ", " ", "\u001c", "\u001e", "\u001b", "\t"} {
		if err := validLine("subject", "a"+br+"local:c1#1 from local:arch", 800, true); kind(err) != "invalid" {
			t.Errorf("a subject with %q: %v", br, err)
		}
		r := SendRequest{To: []string{"arch"}, Subject: "s", Text: "t", IdempotencyKey: "k", Refs: []string{"x" + br + "y"}}
		if err := r.validate(LocalReg); kind(err) != "invalid" {
			t.Errorf("a ref with %q: %v", br, err)
		}
	}
}
