package game

import (
	"errors"
	"testing"
)

func TestSanitizeDisplayName(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr error
	}{
		{name: "empty string", input: "", wantErr: ErrDisplayNameEmpty},
		{name: "whitespace only", input: "   \t\n  ", wantErr: ErrDisplayNameEmpty},
		{name: "only bidi and zwj", input: "\u202E\u200D\u200B\uFEFF", wantErr: ErrDisplayNameEmpty},
		{name: "collapses whitespace and trims", input: "  Ada   Lovelace\t ", want: "Ada Lovelace"},
		{name: "strips bidi override and zwj", input: "A\u202Eda\u200D!\u2066", want: "Ada!"},
		{name: "keeps script literal text", input: "  <script>  x  ", want: "<script> x"},
		{name: "keeps short html literal", input: "  <b>  hi  </b> ", want: "<b> hi </b>"},
		{name: "exact 20 ascii runes", input: "12345678901234567890", want: "12345678901234567890"},
		{name: "25 ascii runes rejected", input: "1234567890123456789012345", wantErr: ErrDisplayNameTooLong},
		{name: "emoji rune count allowed", input: "🔥🎨✨🚀🌟", want: "🔥🎨✨🚀🌟"},
		{name: "multibyte exactly 20 runes", input: "αβγδεζηθικλμνξοπρστυ", want: "αβγδεζηθικλμνξοπρστυ"},
		{name: "multibyte 21 runes rejected", input: "αβγδεζηθικλμνξοπρστυφ", wantErr: ErrDisplayNameTooLong},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := SanitizeDisplayName(tc.input)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("expected error %v, got %v (value %q)", tc.wantErr, err, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("expected %q, got %q", tc.want, got)
			}
		})
	}
}
