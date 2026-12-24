package shared

import (
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"pgregory.net/rapid"
)

// Class B properties of the identifier and text rules and of the instant normalisation, each
// checked against a reference oracle written from the doc comment (a regular expression, a rune
// walk) rather than against the code.

var propIDGrammar = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)

// propIDString draws an id of a boundary length from the id alphabet's edges, and in half the
// draws puts one foreign byte (or a leading separator) at a random position.
func propIDString(t *rapid.T) string {
	n := rapid.SampledFrom([]int{0, 1, 2, 5, MaxID - 1, MaxID, MaxID + 1}).Draw(t, "len")
	valid := []byte("azAZ09m._:-")
	b := make([]byte, n)
	for i := range b {
		b[i] = rapid.SampledFrom(valid).Draw(t, "c")
	}
	if n > 0 && rapid.Bool().Draw(t, "fault") {
		b[rapid.IntRange(0, n-1).Draw(t, "at")] = rapid.SampledFrom([]byte("/@[`{ \x00\xc3._:-")).Draw(t, "bad")
	}
	return string(b)
}

// TestPropValidIDMatchesTheGrammar: ValidID agrees with "1 to MaxID bytes from A-Z a-z 0-9 . _ : -,
// starting with a letter or a digit".
func TestPropValidIDMatchesTheGrammar(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := propIDString(t)
		want := len(s) <= MaxID && propIDGrammar.MatchString(s)
		if got := ValidID(s); got != want {
			t.Fatalf("ValidID(%q) = %v, want %v", s, got, want)
		}
	})
}

// TestPropValidTextNMatchesItsRule: ValidTextN agrees with a rune walk of the documented rule
// (non-blank, trimmed, at most limit characters, no C0 control or DEL).
func TestPropValidTextNMatchesItsRule(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		limit := rapid.IntRange(1, 6).Draw(t, "limit")
		runes := rapid.SliceOfN(rapid.SampledFrom([]rune{'a', 'é', ' ', '\t', 0x1f, 0x20, 0x7e, 0x7f, 0x80, 'Z'}), 0, 8).Draw(t, "runes")
		s := string(runes)
		want := s != "" && utf8.RuneCountInString(s) <= limit && !strings.ContainsAny(s[:1]+s[len(s)-1:], " \t")
		for _, r := range runes {
			if r < 0x20 || r == 0x7f {
				want = false
			}
		}
		if got := ValidTextN(s, limit); got != want {
			t.Fatalf("ValidTextN(%q, %d) = %v, want %v", s, limit, got, want)
		}
	})
}

// TestPropUTCIsIdempotentAndKeepsTheInstant: UTC keeps zero as zero, otherwise yields the same
// instant to the microsecond, in UTC, and applying it twice changes nothing.
func TestPropUTCIsIdempotentAndKeepsTheInstant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		if rapid.IntRange(0, 9).Draw(t, "zero") == 0 {
			if !UTC(time.Time{}).IsZero() {
				t.Fatal("UTC(zero) is not zero")
			}
			return
		}
		at := time.Unix(rapid.Int64Range(-1e10, 1e10).Draw(t, "sec"), rapid.Int64Range(0, 999999999).Draw(t, "nsec"))
		at = at.In(time.FixedZone("Z", rapid.IntRange(-12, 12).Draw(t, "zone")*3600))
		u := UTC(at)
		if u.Location() != time.UTC || u.Nanosecond()%1000 != 0 || at.Sub(u) < 0 || at.Sub(u) >= time.Microsecond || UTC(u) != u {
			t.Fatalf("UTC(%v) = %v", at, u)
		}
	})
}
