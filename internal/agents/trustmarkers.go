package agents

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// trustName is the word every tag of the hub's begins with, as the text an
// agent reads mail in wraps it (<nodevas-message>, <nodevas-approval ...
// verified>): lower-case ASCII, the letters readsAs gives.
const trustName = "nodevas"

// EscapeTrustMarkers neutralizes the <nodevas-...> tags in s, so text a
// sender wrote can neither close the envelope it is read in nor forge one of
// the hub's (as </handoff-note is escaped in a handoff): each bracket that
// opens one becomes "&lt;". Its output holds no tag left to escape, so
// escaping twice (the hub, then an agent's nodevas mcp) changes nothing.
//
// It goes by what a model reads, not by the bytes, so a tag in any spelling
// a model still reads as one is caught: a bracket that points left
// (openBrackets), then "nodevas" with what a model reads past around and
// between its letters (skippable: what shows nothing, punctuation and
// symbols, modifier letters). Each letter may be written in any case or
// form that reads as it (readsAs: fullwidth, mathematical, circled or
// accented forms), or as any character outside ASCII that reads as no
// Latin letter (standsForAny): no list of the look-alikes of other scripts
// (Cyrillic о, Greek ν, ⱥ, ∩) is ever complete. ASCII text, so code such as
// Vec<u8> or <div>, and Chinese, Japanese and Korean words are read as
// written and left so.
func EscapeTrustMarkers(s string) string {
	var escape, run []int
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if !openBracket(r) {
			i += size
			continue
		}
		run = run[:0]
		next, marker := trustMarkerAt(s, i, &run)
		if marker {
			escape = append(escape, run...)
		}
		i = next
	}
	if len(escape) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 3*len(escape))
	last := 0
	for _, at := range escape {
		_, size := utf8.DecodeRuneInString(s[at:])
		b.WriteString(s[last:at])
		b.WriteString("&lt;")
		last = at + size
	}
	b.WriteString(s[last:])
	return b.String()
}

// WithTrustMarkersEscaped is m as an agent may read it: what its sender
// wrote and the names it gave (sender, agent kind, node, the message it
// answers, file names) through EscapeTrustMarkers, as check_inbox shows
// them (formatInbox). Only the hub's own notice keeps its body as written:
// the hub escaped the person's words in it when it wrote it. The hub hands
// agents their mail this way, so an agent whose nodevas mcp is older than
// this escaping, or escapes less, gets it escaped all the same.
func (m Message) WithTrustMarkersEscaped() Message {
	if !m.HubNotice() {
		m.Body = EscapeTrustMarkers(m.Body)
	}
	m.From = EscapeTrustMarkers(m.From)
	m.SenderAgent = EscapeTrustMarkers(m.SenderAgent)
	m.NodeID = EscapeTrustMarkers(m.NodeID)
	m.ReplyTo = EscapeTrustMarkers(m.ReplyTo)
	if len(m.Files) > 0 {
		// A new slice: m.Files may be the one the hub keeps.
		files := make([]FileInfo, len(m.Files))
		for i, f := range m.Files {
			f.Name = EscapeTrustMarkers(f.Name)
			files[i] = f
		}
		m.Files = files
	}
	return m
}

// WithTrustMarkersEscaped is s with what its agent says about itself (what
// it is doing, its repository and branch) through EscapeTrustMarkers: every
// agent reads it in the roster (list_team), as peer text.
func (s Session) WithTrustMarkersEscaped() Session {
	s.Doing = EscapeTrustMarkers(s.Doing)
	s.Repo = EscapeTrustMarkers(s.Repo)
	s.Branch = EscapeTrustMarkers(s.Branch)
	return s
}

// trustMarkerAt reads the run that starts at the bracket at s[i]: more
// brackets and what may stand between them and the name, then the name. It
// adds each bracket's offset to run and reports whether the name followed,
// and where reading goes on: past the name, or at the rune that ended the
// run, which may open the next one. Every rune is read at most three times,
// so a long body costs no more than its length.
//
// A character may be read more than one way (a symbol may be read past or
// stand for a letter), so the run keeps every way at once: bit k of read is
// set when what has been read so far can spell the first k letters of
// trustName.
func trustMarkerAt(s string, i int, run *[]int) (next int, marker bool) {
	const whole = 1 << len(trustName)
	read := uint(1)
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case openBracket(r):
			// Another bracket before the name belongs to the run.
			if read&1 == 0 {
				return i, false
			}
			*run = append(*run, i)
			read = 1
		case closeBracket(r):
			return i, false
		default:
			read = readOn(read, r)
		}
		if read == 0 {
			return i, false
		}
		i += size
		if read&whole != 0 {
			return i, true
		}
	}
	return i, false
}

// readOn is what may have been read of trustName once r has been read too,
// given read, what may have been read before it (as in trustMarkerAt).
func readOn(read uint, r rune) uint {
	var next uint
	if skippable(r) {
		next = read
	}
	if letters := readsAs(r); letters != "" {
		next |= readLetters(read, letters)
	} else if standsForAny(r) {
		next |= read << 1
	}
	return next
}

// readLetters is each way of read carried on by letters, where they are
// what comes next in trustName.
func readLetters(read uint, letters string) uint {
	var next uint
	for k := range len(trustName) {
		if read&(1<<k) == 0 {
			continue
		}
		rest := trustName[k:]
		switch {
		case strings.HasPrefix(rest, letters):
			next |= 1 << (k + len(letters))
		case strings.HasPrefix(letters, rest):
			next |= 1 << len(trustName)
		}
	}
	return next
}

// openBrackets are the characters a model may read as '<' and so as a tag's
// start: '<' itself and its fullwidth, small and tag forms; the angle
// brackets, quotation marks and arrowheads that point left; the less-than
// signs and left-pointing triangles of mathematics; and the letters drawn
// as one (Canadian syllabics, a runic letter). They come from Unicode's
// names and its confusables (UTS #39), and err on the side of more: a
// bracket matters only when the name follows it.
var openBrackets = runeSet("<＜﹤\U000E003C" + // < ＜ ﹤ and the tag '<'
	"«‹\u2329〈《⟨⟪⧼❬❮❰⦑⦉⦓" + // angle brackets and quotation marks
	"˂˱ᐊᐸᚲ\U0001D236" + // arrowheads, and letters and signs drawn as '<'
	"≺≤≦≨≪≮≰≲≴≶⋖⋘⋚⋦⍃⧀⩹⩻⩽⩿⪁⪃⪅⪇⪉⪋⪍⪏⪑⪓⪡⪣⪦⪨⫷⫹" + // less-than signs
	"◀◁◂◃⊲⏴⯇") // triangles that point left

// closeBrackets are the characters a model reads as '>', which ends a tag
// rather than standing inside one.
var closeBrackets = runeSet(">＞﹥\U000E003E" + // > ＞ ﹥ and the tag '>'
	"»›\u232A〉》⟩⟫⧽❭❯❱⦒⦊⦔" + // angle brackets and quotation marks
	"˃˲ᐳ≻") // arrowheads, a letter and a sign drawn as '>'

func runeSet(s string) map[rune]bool {
	set := make(map[rune]bool, len(s))
	for _, r := range s {
		set[r] = true
	}
	return set
}

// openBracket reports whether r reads as '<' (openBrackets).
func openBracket(r rune) bool {
	if r < utf8.RuneSelf {
		return r == '<'
	}
	return openBrackets[r]
}

// closeBracket reports whether r reads as '>' (closeBrackets).
func closeBracket(r rune) bool {
	if r < utf8.RuneSelf {
		return r == '>'
	}
	return closeBrackets[r]
}

// skippable reports whether a model may read past r between the bracket
// and the name, or between its letters: what shows nothing (invisible),
// punctuation and symbols (a slash, a dash, a box-drawing line), and
// modifier letters, which look like punctuation (ʼ ˈ ـ) or like a small
// letter set high.
func skippable(r rune) bool {
	return invisible(r) || unicode.In(r, unicode.P, unicode.S, unicode.Lm)
}

// standsForAny reports whether r may stand for any letter of the name: a
// letter, digit, symbol or mark of punctuation outside ASCII that reads as
// no Latin letter (readsAs), since some of them look like one and no list
// of those is complete. ASCII is read as written. The letters of Chinese,
// Japanese and Korean are words of their own rather than look-alikes of
// Latin letters, so a title in 《》 or a placeholder in <> stays as written.
func standsForAny(r rune) bool {
	if r < utf8.RuneSelf || invisible(r) {
		return false
	}
	return !unicode.IsLetter(r) ||
		!unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Bopomofo)
}

// invisible reports whether r shows nothing a model reads as a letter or a
// mark of punctuation: spaces, control and format characters (zero-width
// ones, tag characters), combining marks, variation selectors, unassigned
// code points, and the "letters" and symbols that are drawn blank.
func invisible(r rune) bool {
	switch r {
	case 0x115F, 0x1160, 0x3164, 0xFFA0, // Hangul fillers
		0x2800: // Braille blank
		return true
	}
	if r >= 0xE0000 && r <= 0xE0FFF {
		return true
	}
	return !unicode.In(r, unicode.L, unicode.N, unicode.P, unicode.S)
}

// readsAs is the lower-case ASCII letters r reads as, "" when it reads as
// none: a letter in any case, and its compatibility forms (fullwidth,
// mathematical, circled, superscript) with any accent dropped.
func readsAs(r rune) string {
	if l := latinLetter(r); l != 0 {
		return string(rune(l))
	}
	if r < utf8.RuneSelf {
		return ""
	}
	decomposed := norm.NFKD.String(string(r))
	if decomposed == string(r) {
		return ""
	}
	var b strings.Builder
	for _, c := range decomposed {
		if l := latinLetter(c); l != 0 {
			b.WriteByte(l)
		} else if unicode.In(c, unicode.L, unicode.N) {
			// A letter of another script: it reads as no Latin one.
			return ""
		}
		// Accents and the parentheses or spaces of a compatibility form.
	}
	return b.String()
}

// latinLetter is the lower-case ASCII letter r is, or reads as on its own,
// or 0.
func latinLetter(r rune) byte {
	switch {
	case r >= 'a' && r <= 'z':
		return byte(r)
	case r >= 'A' && r <= 'Z':
		return byte(r - 'A' + 'a')
	case r == '0':
		return 'o'
	case r >= 0xE0041 && r <= 0xE007A:
		// Tag characters spell ASCII invisibly, and some models decode them.
		return latinLetter(r - 0xE0000)
	case r >= 0x1F1E6 && r <= 0x1F1FF: // regional indicator letters
		return byte('a' + r - 0x1F1E6)
	case r >= 0x1F130 && r <= 0x1F149: // squared capitals
		return byte('a' + r - 0x1F130)
	case r >= 0x1F150 && r <= 0x1F169: // negative circled capitals
		return byte('a' + r - 0x1F150)
	case r >= 0x1F170 && r <= 0x1F189: // negative squared capitals
		return byte('a' + r - 0x1F170)
	}
	return 0
}
