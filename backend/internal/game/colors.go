package game

import (
	"fmt"
	"math"
	"strings"

	"github.com/google/uuid"
)

// Palette contains 20 distinct, matte Risograph-inspired colors with solid contrast
// against the warm paper ground (#F6F5F1).
var Palette = []string{
	"#C94A38", // Vermilion Red
	"#2D6A7B", // Prussian Teal
	"#3E7A56", // Pine Green
	"#C47D27", // Ochre Amber
	"#5E4B8B", // Slate Plum
	"#B35370", // Dusty Berry
	"#3565A3", // Cobalt Ink
	"#7A6A47", // Raw Umber
	"#2F7F6F", // Verdigris
	"#AD4A5F", // Madder Rose
	"#566E3D", // Moss Olive
	"#9E5B37", // Burnt Sienna
	"#48588E", // Indigo Wash
	"#8B4E75", // Mulberry
	"#3D748F", // Mineral Blue
	"#947228", // Mustard Gold
	"#6E4C4B", // Cocoa Rust
	"#4A7C6D", // Sage Slate
	"#A34E3C", // Terracotta
	"#586375", // Iron Blue-Grey
}

var nameAdjectives = []string{
	"Brisk", "Cedar", "Cobalt", "Crisp", "Dapper", "Flint",
	"Mellow", "Mossy", "Nimble", "Ochre", "Quiet", "Rusty",
	"Slate", "Spruce", "Swift", "Timber", "Umber", "Woven",
}

var nameNouns = []string{
	"Badger", "Compass", "Finch", "Fox", "Grove", "Harbor",
	"Heron", "Loom", "Maple", "Mason", "Otter", "Quill",
	"Ridge", "Robin", "Scout", "Stone", "Tile", "Wren",
}

// PickColor selects the least-used color from Palette using seed for deterministic
// tie-breaking. When all 20 palette colors are already used at equal/higher counts
// (e.g. player #21+), it falls back to a deterministic golden-angle HSL-to-hex generator
// with matte saturation (48-58%) and lightness (42-54%).
func PickColor(usage map[string]int, seed int64) string {
	minCount := math.MaxInt
	maxCount := 0
	for _, c := range Palette {
		n := usage[strings.ToUpper(c)] + usage[strings.ToLower(c)]
		if strings.ToUpper(c) == strings.ToLower(c) {
			n = usage[c]
		}
		if n < minCount {
			minCount = n
		}
		if n > maxCount {
			maxCount = n
		}
	}

	if minCount == 0 || minCount < maxCount {
		var candidates []string
		for _, c := range Palette {
			n := usage[strings.ToUpper(c)] + usage[strings.ToLower(c)]
			if n == minCount {
				candidates = append(candidates, c)
			}
		}
		idx := positiveMod(seed, len(candidates))
		return candidates[idx]
	}

	// All 20 palette colors are in use at equal/higher counts: use golden-angle hue spacing.
	step := seed
	if step < 0 {
		step = -step
	}
	hue := math.Mod(float64(step+int64(len(usage)))*137.508, 360.0)
	// Bound saturation to [0.48, 0.58] and lightness to [0.42, 0.54] for matte contrast.
	sat := 0.48 + float64(positiveMod(step, 11))*0.01
	light := 0.42 + float64(positiveMod(step/11, 13))*0.01
	return hslToHex(hue, sat, light)
}

// DefaultDisplayName generates a short, friendly default name capped at 20 characters
// derived deterministically from the user's UUID.
func DefaultDisplayName(id uuid.UUID) string {
	adj := nameAdjectives[int(id[0])%len(nameAdjectives)]
	noun := nameNouns[int(id[1])%len(nameNouns)]
	suffix := fmt.Sprintf("%02x", id[15])
	name := fmt.Sprintf("%s%s-%s", adj, noun, suffix)
	if len([]rune(name)) > 20 {
		name = string([]rune(name)[:20])
	}
	return name
}

func positiveMod(n int64, m int) int {
	if m <= 0 {
		return 0
	}
	r := int(n % int64(m))
	if r < 0 {
		r += m
	}
	return r
}

func hslToHex(h, s, l float64) string {
	c := (1.0 - math.Abs(2.0*l-1.0)) * s
	x := c * (1.0 - math.Abs(math.Mod(h/60.0, 2.0)-1.0))
	m := l - c/2.0

	var r1, g1, b1 float64
	switch {
	case h < 60:
		r1, g1, b1 = c, x, 0
	case h < 120:
		r1, g1, b1 = x, c, 0
	case h < 180:
		r1, g1, b1 = 0, c, x
	case h < 240:
		r1, g1, b1 = 0, x, c
	case h < 300:
		r1, g1, b1 = x, 0, c
	default:
		r1, g1, b1 = c, 0, x
	}

	r := int(math.Round((r1 + m) * 255))
	g := int(math.Round((g1 + m) * 255))
	b := int(math.Round((b1 + m) * 255))
	return fmt.Sprintf("#%02X%02X%02X", r, g, b)
}
