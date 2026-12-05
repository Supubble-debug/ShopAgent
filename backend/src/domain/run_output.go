package domain

// A consistent database view of a run and its replay log. Reset means the
// consumer must replace its answer with Snapshot before using LastSeq.
type RunOutput struct {
	Snapshot AgentRun
	Events   []SSEEvent
	LastSeq  int64
	Reset    bool
	Enabled  bool
}
