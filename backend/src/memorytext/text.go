// Package memorytext defines the exact history candidate truncation contract.
package memorytext

import "strings"

const DefaultMaxTurnChars = 1200

func Normalize(text string) string { return strings.TrimSpace(text) }
func Truncate(text string, limit int) string {
	r := []rune(Normalize(text))
	if len(r) <= limit {
		return string(r)
	}
	return string(r[:limit]) + "..."
}
