package coordinator

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxName is the longest name, in characters, a participant may be shown by.
const maxName = 64

// maxMarks is the most marks a name stacks above or below one character
// (non-spacing and enclosing: Mn, Me): a letter takes one or two (a
// Vietnamese vowel, a Hebrew point and dagesh), a Burmese syllable up to
// four (ညှို့); a stack of dozens paints over the names around it (audit
// L22). maxAllMarks is the most marks of any kind,
// spacing ones (Mc) set beside the letter among them, on one character: a
// Burmese syllable takes five (ကျော် takes four, မြှော် five).
const (
	maxMarks    = 4
	maxAllMarks = 8
)

// blank are printable characters known to draw nothing which Unicode's
// properties do not mark as ignorable (audit I2): BRAILLE PATTERN BLANK; the
// OBJECT REPLACEMENT CHARACTER, which stands in for an object no name holds;
// MUSICAL SYMBOL NULL NOTEHEAD; and KHITAN SMALL SCRIPT FILLER. A name of
// them looks empty, or pads another. It is a list of those known, not of
// every one a font might leave blank.
var blank = map[rune]bool{0x2800: true, 0xFFFC: true, 0x1D159: true, 0x16FE4: true}

var (
	// errNameLength is a name that is empty, or longer than maxName characters.
	errNameLength = errors.New("a name is 1 to 64 characters")
	// errNameCharacters is a name holding what could pass for something else.
	errNameCharacters = errors.New("a name cannot hold control or invisible characters")
	// errNameVisible is a name with nothing in it to read.
	errNameVisible = errors.New("a name holds at least one letter or digit")
	// errNameMarks is a name stacking more than maxMarks marks above or
	// below a character, or more than maxAllMarks of any kind on one.
	errNameMarks = fmt.Errorf("a name holds at most %d accents or marks above or below a character, and %d of any kind on one", maxMarks, maxAllMarks)
)

// OpenName returns the display name requested for open registration.
func OpenName(s string) (string, error) {
	if strings.TrimSpace(s) == "" {
		return "anonymous", nil
	}
	return cleanName(s)
}

// cleanName returns the name a participant asked to be shown by, as the
// transcript shows it: trimmed, its runs of spaces made one. Letters, digits,
// spaces and punctuation of any script will do: "Jane Smith", "Zoë", "李雷".
// It refuses what could pass for something else: control characters (a new
// line forging a line of the coordinator's log), invisible formatting
// (right-to-left overrides that make one name read as another), and the
// other characters shown as nothing at all (default-ignorables, variation
// selectors, and the blank ones those leave out), which could make a name
// look empty or like another (audit R-048, I2); and more marks on one
// character than maxMarks above or below it, or maxAllMarks in all, which
// draw over the names around it (audit L22). A name holds at least one letter or digit.
func cleanName(s string) (string, error) {
	if !utf8.ValidString(s) {
		return "", errNameCharacters
	}
	name := strings.Join(strings.Fields(s), " ")
	if n := utf8.RuneCountInString(name); n == 0 || n > maxName {
		return "", errNameLength
	}
	visible, stacked, marks := false, 0, 0
	for _, r := range name {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) ||
			!unicode.IsPrint(r) && r != ' ' || blank[r] {
			return "", errNameCharacters
		}
		switch {
		case unicode.In(r, unicode.Mn, unicode.Me):
			stacked++
			marks++
		case unicode.Is(unicode.Mc, r):
			marks++
		default:
			stacked, marks = 0, 0
		}
		if stacked > maxMarks || marks > maxAllMarks {
			return "", errNameMarks
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			visible = true
		}
	}
	if !visible {
		return "", errNameVisible
	}
	return name, nil
}
