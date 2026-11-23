package domain

type KnowledgeCoverage struct {
	Status        string                      `json:"status"`
	ProductID     string                      `json:"product_id,omitempty"`
	Paths         []KnowledgeCoveragePath     `json:"paths"`
	Decisions     []KnowledgeCoverageDecision `json:"decisions"`
	Gaps          []string                    `json:"gaps"`
	Partial       bool                        `json:"partial"`
	Queries       int                         `json:"queries"`
	MaxQueries    int                         `json:"max_queries"`
	MaxCandidates int                         `json:"max_candidates"`
	Candidates    int                         `json:"candidates"`
	BodyChars     int                         `json:"body_chars"`
	MaxBodyChars  int                         `json:"max_body_chars"`
	TimeoutMS     int                         `json:"timeout_ms"`
	Sufficiency   string                      `json:"sufficiency"`
}
type KnowledgeCoveragePath struct {
	Path       string `json:"path"`
	Status     string `json:"status"`
	Candidates int    `json:"candidates"`
	Accepted   int    `json:"accepted"`
}
type KnowledgeCoverageDecision struct {
	ChunkID    string `json:"chunk_id,omitempty"`
	DocumentID string `json:"document_id,omitempty"`
	Path       string `json:"path"`
	Reason     string `json:"reason"`
	Accepted   bool   `json:"accepted"`
}
