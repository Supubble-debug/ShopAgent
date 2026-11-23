package agent

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Only the current question, never quoted titles in appended history.
func explicitDocumentTitle(query string) string {
	query = strings.Split(query, "\n\n相关会话记忆：")[0]
	if !strings.Contains(query, "根据") && !strings.Contains(query, "依据") && !strings.Contains(query, "只使用") && !strings.Contains(query, "仅使用") {
		return ""
	}
	matches := regexp.MustCompile(`《([^《》]+)》`).FindAllStringSubmatch(query, -1)
	title := ""
	for _, m := range matches {
		v := strings.TrimSpace(m[1])
		if title != "" && title != v {
			return ""
		}
		title = v
	}
	return title
}
func documentScopedArguments(raw json.RawMessage, title string) (json.RawMessage, *toolArgumentError) {
	validated, err := decodeReadArguments(toolSearchKnowledge, raw, false)
	if err != nil {
		return nil, err
	}
	args := map[string]any{"query": validated.Query, "limit": validated.Limit, "document_title": title}
	if validated.ProductID != "" {
		args["product_id"] = validated.ProductID
	}
	// A model-proposed ID cannot override the user's title. ID-based disambiguation
	// remains possible on the tool API when no single quoted title is enforced.
	delete(args, "document_id")
	if args["query"] == title {
		args["query"] = ""
	}
	b, _ := json.Marshal(args)
	if _, err := decodeReadToolArguments(toolSearchKnowledge, b); err != nil {
		return nil, err
	}
	return b, nil
}
