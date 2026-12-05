package domain

// nil on historical runs means unrecorded, not not_attempted or success.
type GenerationIssue struct {
	Stage string `json:"stage"`
	Code  string `json:"code"`
}
type GenerationSummary struct {
	GenerationStatus  string            `json:"generation_status"`
	FallbackUsed      bool              `json:"fallback_used"`
	FallbackReason    string            `json:"fallback_reason,omitempty"`
	Issues            []GenerationIssue `json:"issues,omitempty"`
	TerminationReason string            `json:"termination_reason,omitempty"`
	ProtocolComplete  bool              `json:"protocol_complete"`
	HadPartialOutput  bool              `json:"had_partial_output"`
	AnswerQuality     string            `json:"answer_quality"`
	DeliveryStatus    string            `json:"delivery_status"`
	Canceled          bool              `json:"canceled"`
}
