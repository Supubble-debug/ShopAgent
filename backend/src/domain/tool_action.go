package domain

// A server-issued action is a step, not a tool-call attempt or a business target.
// Request encoding is still ToolWriteRequest.Canonical; metadata never changes it.
type ToolAction struct {
	ActionRef   string `json:"action_ref"`
	OperationID string `json:"operation_id"`
	DependsOn   string `json:"depends_on,omitempty"`
	Tool        string `json:"tool"`
	RequestJSON string `json:"request_json"`
	RequestHash string `json:"request_hash"`
}

type ToolActionPlan struct {
	Version  int          `json:"version"`
	PlanID   string       `json:"plan_id"`
	RunID    string       `json:"run_id"`
	TargetID string       `json:"target_id"`
	Mode     string       `json:"mode"`
	Actions  []ToolAction `json:"actions"`
}
