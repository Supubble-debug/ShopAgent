package store

// ConversationHistoryEligibilitySQL is shared by live retrieval and the read-only
// audit. Account/session/window/limit are applied separately by the caller.
const ConversationHistoryEligibilitySQL = `
 FROM agent_runs ar
 JOIN user_messages um ON um.message_id = ar.message_id AND um.account_id = ar.account_id
 JOIN chat_sessions cs ON cs.session_id = ar.session_id AND cs.account_id = ar.account_id
 WHERE ar.status = 'completed'
 AND COALESCE(ar.content, '') <> ''
 AND cs.deleted_at IS NULL
`
