package lanparty

import (
	"fmt"
	"math/rand"
	"strings"
	"time"
)

// Word lists for generating memorable room codes
var adjectives = []string{
	"BLUE", "RED", "GREEN", "GOLD", "PINK", "COOL", "FAST", "EPIC",
	"WILD", "DARK", "BRIGHT", "SWIFT", "BOLD", "MEGA", "SUPER", "ULTRA",
	"HAPPY", "LUCKY", "CRAZY", "LAZY", "FUZZY", "SHINY", "SPICY", "COSMIC",
	"CYBER", "NEON", "RETRO", "TURBO", "HYPER", "MAGIC", "NINJA", "PIXEL",
}

var nouns = []string{
	"PANDA", "PIZZA", "SHARK", "TIGER", "EAGLE", "DRAGON", "ROBOT", "WIZARD",
	"FISH", "BEAR", "WOLF", "LION", "HAWK", "SNAKE", "PHOENIX", "KRAKEN",
	"TACO", "BURGER", "WAFFLE", "DONUT", "COOKIE", "NOODLE", "PRETZEL", "MUFFIN",
	"COMET", "ROCKET", "LASER", "THUNDER", "STORM", "BLAZE", "FROST", "SHADOW",
}

var rng *rand.Rand

func init() {
	rng = rand.New(rand.NewSource(time.Now().UnixNano()))
}

// GenerateRoomCode creates a human-readable room code like "COOL-PANDA-42"
func GenerateRoomCode() string {
	adj := adjectives[rng.Intn(len(adjectives))]
	noun := nouns[rng.Intn(len(nouns))]
	num := rng.Intn(100) // 0-99

	return fmt.Sprintf("%s-%s-%d", adj, noun, num)
}

// ValidateRoomCode checks if a room code looks valid
func ValidateRoomCode(code string) bool {
	code = strings.ToUpper(strings.TrimSpace(code))

	// Should have format WORD-WORD-NUMBER
	parts := strings.Split(code, "-")
	if len(parts) != 3 {
		return false
	}

	// Check each part is non-empty
	for _, part := range parts {
		if len(part) == 0 {
			return false
		}
	}

	// Last part should be numeric
	for _, c := range parts[2] {
		if c < '0' || c > '9' {
			return false
		}
	}

	return true
}

// NormalizeRoomCode normalizes a room code to uppercase
func NormalizeRoomCode(code string) string {
	return strings.ToUpper(strings.TrimSpace(code))
}
