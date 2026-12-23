// Sanitization at the trust boundary: every string the device sends is
// reduced to printable runes before it reaches the terminal, and to grapheme
// clusters short enough for the frame to clip.

package protocol

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"golang.org/x/text/unicode/norm"
)

// Track is the now-playing schema: the fields the tunnel pushes on a track
// change (TIT, ART, ALB) and the service named when playback starts (VND).
// Each is control-stripped on the way in. There is no position, duration,
// format or cover: the tunnel carries none of them.
type Track struct {
	TrackName string
	Artist    string
	Album     string
	Service   string // the VND word, e.g. "spotify" ("" until the device names one)
}

// Printable strips control characters from a device-supplied string before it
// reaches the terminal, so a raw ESC/BEL/C1 byte can't start an escape
// sequence (SGR colour bleed, an injected OSC-8 hyperlink) in the rendered
// frame; a separator (NBSP, a tab, a line break) becomes one ASCII space. It
// does not trim: a space at either edge stays (only Bounded trims). It is the
// exported form of printable, for the few device-string boundaries outside
// this package (the mDNS device name, the tunnel's frames, the vendor's
// replies).
func Printable(s string) string { return printable(s) }

// Bounded is Printable(s) cut to n runes and trimmed: the bound for a device
// string that lands in a fixed-width spot (a source name, a preset label, a
// ZeroConf field). The cut and the trim can leave a zero-width joiner at an
// edge, which printable keeps only between two runes, so the result is
// stripped once more.
func Bounded(s string, n int) string {
	s = printable(s)
	if n < 0 {
		n = 0
	}
	i := 0
	for j := range s {
		if i == n {
			s = s[:j]
			break
		}
		i++
	}
	return printable(strings.TrimSpace(s))
}

// maxMarkRun caps consecutive combining marks (category M) kept by printable.
// Marks are neither C nor Z, so a "zalgo" flood (one base rune + tens of
// thousands of U+0301) would otherwise pass the strip whole — and because a
// mark run is a single grapheme cluster, ansi.Truncate can never clip it, so
// one hostile device string would dump the entire run into the terminal on
// every frame. Three consecutive marks accommodate real orthographies (Thai
// vowel + tone stacks, emoji VS16 + keycap) while bounding the flood.
const maxMarkRun = 3

// maxClusterRunes caps the runes of one grapheme cluster kept by printable.
// The mark cap above bounds one kind of cluster only: a run of Hangul leading
// consonants (U+1100, category Lo), of emoji skin-tone modifiers (U+1F3FB,
// Sk) or of emoji chained by ZWJ is one cluster too, which the frame measures
// at one or two cells and cannot clip, while a terminal that measures per
// code point paints two cells for each rune — 200 runes, 400 cells, a wrapped
// line on every frame. Ten runes is the longest emoji sequence Unicode
// recommends (a kiss with two skin tones); a Devanagari conjunct of five
// consonants is nine.
const maxClusterRunes = 10

// zwj is U+200D ZERO WIDTH JOINER — category Cf, so Python's isprintable
// rejects it, but stripping it decomposes emoji ZWJ sequences (a family emoji
// renders as its member emoji), which real Spotify metadata carries.
const zwj = '\u200d'

// spaceLike reports a rune that separates words without being the ASCII
// space: every other Separator (Zs, Zl, Zp: NBSP, the ideographic space, the
// line and paragraph separators) and the tab, CR and LF. Dropped, they glued
// the words either side together ("Daft\u00a0Punk" read "DaftPunk").
func spaceLike(c rune) bool {
	return c == '\t' || c == '\n' || c == '\r' || (c != ' ' && unicode.Is(unicode.Z, c))
}

// printable strips control characters the way CPython's str.isprintable
// rejects them: non-printable == category Other (C*) or Separator (Z*), except
// the ASCII space. Go's unicode.C holds the unassigned code points (Cn) since
// Go 1.25, as Python's test does, so a rune assigned only in a Unicode version
// newer than the toolchain's tables is stripped as well: nothing is known
// about how wide it is, or whether it is a format control.
//
// Deliberate deviations from the plain Python semantics, all at the same
// trust boundary:
//   - the input is NFC-normalized first, so decomposed metadata (NFD "Café"
//     from macOS/AirPlay sources) reaches the width math in the same form the
//     terminal displays — and again last: a stripped control between two
//     runes that compose ("e", BEL, U+0301) leaves them adjacent, and the
//     result must be NFC too, or a second pass would change it;
//   - a separator is not dropped but becomes an ASCII space (see spaceLike),
//     one for a whole run of them, and the ASCII spaces right after such a
//     run fold into it ("Line1\r\n  Line2" is "Line1 Line2"). Nothing is
//     trimmed: a space at either edge stays, the caller's own included;
//   - runs of combining marks are capped at maxMarkRun (zalgo flood), and
//     every grapheme cluster at maxClusterRunes (see capClusters);
//   - a ZWJ is kept when (and only when) it sits between two kept runes, so
//     emoji ZWJ sequences survive while the invisible-character class stays
//     stripped everywhere else. Neither of them is a space: beside a space
//     a ZWJ joins nothing, and it would shield that space from a trim.
func printable(s string) string {
	s = norm.NFC.String(s)
	var b strings.Builder
	marks := 0         // consecutive combining marks kept
	joinArmed := false // a ZWJ waiting for a kept rune on its right
	sep := false       // the output ends in the space that stands for a separator run
	var last rune      // the last kept rune
	for _, c := range s {
		if c == zwj {
			joinArmed = b.Len() > 0 && last != ' '
			continue
		}
		if spaceLike(c) {
			if last != ' ' {
				b.WriteByte(' ')
				last, marks = ' ', 0
			}
			joinArmed, sep = false, true
			continue
		}
		if unicode.Is(unicode.C, c) || (c == ' ' && sep) {
			joinArmed = false
			continue
		}
		if unicode.In(c, unicode.M) {
			marks++
			if marks > maxMarkRun {
				continue
			}
		} else {
			marks = 0
		}
		if joinArmed && c != ' ' {
			b.WriteRune(zwj)
		}
		joinArmed, sep = false, false
		b.WriteRune(c)
		last = c
	}
	return capClusters(norm.NFC.String(b.String()))
}

// capClusters cuts every grapheme cluster of s to maxClusterRunes runes, by
// the segmentation the frame itself measures with (ansi). The runes after the
// cut that would still join the kept part go too — whether they belonged to
// the cluster or to the next one, which the cut would otherwise pull in ("L×10
// V×10" is one Hangul cluster again) — so what follows starts a cluster of
// its own and a second pass finds nothing to cut. A ZWJ the cut leaves last
// is dropped first: printable keeps one only between two runes.
func capClusters(s string) string {
	if utf8.RuneCountInString(s) <= maxClusterRunes {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for rest := s; rest != ""; {
		seg, _ := ansi.FirstGraphemeCluster(rest, ansi.GraphemeWidth)
		if seg == "" {
			b.WriteString(rest) // no cluster found: nothing to cut either
			break
		}
		cut, n := len(seg), 0
		for i := range seg {
			if n == maxClusterRunes {
				cut = i
				break
			}
			n++
		}
		if cut == len(seg) {
			b.WriteString(seg)
			rest = rest[len(seg):]
			continue
		}
		head := strings.TrimSuffix(seg[:cut], string(zwj))
		rest = rest[cut:]
		for rest != "" {
			_, size := utf8.DecodeRuneInString(rest)
			if joined, _ := ansi.FirstGraphemeCluster(head+rest[:size], ansi.GraphemeWidth); len(joined) != len(head)+size {
				break
			}
			rest = rest[size:]
		}
		b.WriteString(head)
	}
	return b.String()
}
