package game

import (
	"regexp"
	"testing"

	"github.com/google/uuid"
)

var hexColorRE = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)

func TestPickColorUnusedFirst(t *testing.T) {
	usage := map[string]int{}
	for i := 0; i < len(Palette)-1; i++ {
		usage[Palette[i]] = 1
	}
	want := Palette[len(Palette)-1]
	got := PickColor(usage, 42)
	if got != want {
		t.Fatalf("expected sole unused color %s, got %s", want, got)
	}
}

func TestPickColorLeastUsed(t *testing.T) {
	usage := map[string]int{}
	for i, c := range Palette {
		if i == 3 {
			usage[c] = 1
		} else {
			usage[c] = 2
		}
	}
	want := Palette[3]
	got := PickColor(usage, 7)
	if got != want {
		t.Fatalf("expected least-used color %s, got %s", want, got)
	}
}

func TestPickColorGoldenAngleFallbackBeyondPalette(t *testing.T) {
	usage := map[string]int{}
	for _, c := range Palette {
		usage[c] = 1
	}

	got1 := PickColor(usage, 1)
	if !hexColorRE.MatchString(got1) {
		t.Fatalf("expected valid #RRGGBB fallback color, got %q", got1)
	}
	// Deterministic for same usage & seed.
	if again := PickColor(usage, 1); again != got1 {
		t.Fatalf("expected deterministic color %s, got %s", got1, again)
	}
	// Different seed yields a different fallback color.
	got2 := PickColor(usage, 2)
	if !hexColorRE.MatchString(got2) {
		t.Fatalf("expected valid #RRGGBB fallback color, got %q", got2)
	}
	if got1 == got2 {
		t.Fatalf("expected distinct fallback colors for different seeds, both %s", got1)
	}
}

func TestDefaultDisplayName(t *testing.T) {
	id := uuid.New()
	name := DefaultDisplayName(id)
	if name == "" {
		t.Fatal("expected non-empty default display name")
	}
	if len([]rune(name)) > MaxDisplayNameRunes {
		t.Fatalf("expected display name <= %d runes, got %q (%d)", MaxDisplayNameRunes, name, len([]rune(name)))
	}
}
