package game

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

const MaxDisplayNameRunes = 20

var (
	ErrDisplayNameEmpty   = errors.New("display name must not be empty")
	ErrDisplayNameTooLong = errors.New("display name must be at most 20 characters")
)

// SanitizeDisplayName strips Unicode control characters, format/bidi/zero-width
// characters (unicode.Cf, including U+200B-U+200F, U+202A-U+202E, U+2060-U+2069,
// and U+FEFF), collapses whitespace runs into a single ASCII space, trims ends,
// and enforces a length of 1..20 UTF-8 runes.
//
// Plain sanitized text is preserved without HTML-escaping; clients escape on render.
func SanitizeDisplayName(raw string) (string, error) {
	var b strings.Builder
	b.Grow(len(raw))

	prevSpace := false
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			// Treat line/tab/control whitespace like space so adjacent words don't mash together.
			if r == '\t' || r == '\n' || r == '\r' {
				if b.Len() > 0 && !prevSpace {
					b.WriteByte(' ')
					prevSpace = true
				}
			}
			continue
		}
		if unicode.IsSpace(r) {
			if b.Len() > 0 && !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}

	cleaned := strings.TrimSpace(b.String())
	runeCount := utf8.RuneCountInString(cleaned)
	if runeCount == 0 {
		return "", ErrDisplayNameEmpty
	}
	if runeCount > MaxDisplayNameRunes {
		return "", ErrDisplayNameTooLong
	}

	return cleaned, nil
}
