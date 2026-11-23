package rag

import (
	"regexp"
	"strings"
)

var identityToken = regexp.MustCompile(`(?i)[a-z]+[ -]*[0-9]+[a-z0-9]*(?:[ \t]+(?:pro|max|ultra|plus|mini|air))?`)
var joinedVariant = regexp.MustCompile(`(?i)^([a-z]+[0-9]+)(pro|max|ultra|plus|mini|air)$`)
var identitySpace = regexp.MustCompile(`([a-z]) ([0-9])`)

// Finite lexical identity, not semantic similarity or proof of applicability.
// A generic modifier (Pro) alone is never a model/generation identifier.
func IdentityAnchors(text string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, v := range identityToken.FindAllString(strings.ToLower(text), -1) {
		v = strings.Join(strings.Fields(strings.ReplaceAll(v, "-", " ")), " ")
		v = identitySpace.ReplaceAllString(v, "${1}${2}")
		v = joinedVariant.ReplaceAllString(v, "$1 $2")
		if !seen[v] {
			out = append(out, v)
			seen[v] = true
		}
	}
	return out
}
func IdentityPattern(anchor string) string {
	parts := strings.Fields(anchor)
	base := regexp.QuoteMeta(parts[0])
	if len(parts) > 1 {
		return `(^|[^a-z0-9])` + base + `[[:space:]]*` + regexp.QuoteMeta(parts[1]) + `([^a-z0-9]|$)`
	}
	return `(^|[^a-z0-9])` + base + `(?![[:space:]]*(pro|max|ultra|plus|mini|air)([^a-z0-9]|$))([^a-z0-9]|$)`
}
func IdentityRelevant(query, text string) bool {
	anchors := IdentityAnchors(query)
	if len(anchors) == 0 {
		return true
	}
	actual := IdentityAnchors(text)
	for _, want := range anchors {
		for _, got := range actual {
			if want == got {
				return true
			}
		}
	}
	return false
}
func IdentityConflict(profile, scope string) bool {
	expected := IdentityAnchors(profile)
	actual := IdentityAnchors(scope)
	// If a scope names a generation/model in the same lexical family, it must
	// exactly match. Unrelated numeric specs don't grant model applicability.
	family := func(s string) string { v := strings.Fields(s)[0]; return strings.TrimRight(v, "0123456789") }
	for _, got := range actual {
		for _, want := range expected {
			if family(got) == family(want) && got != want {
				return true
			}
		}
	}
	return false
}
