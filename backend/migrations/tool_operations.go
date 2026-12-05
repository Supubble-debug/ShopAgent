package migrations

import _ "embed"

//go:embed 005_tool_operations.sql
var ToolOperations string

//go:embed 007_tool_action_plans.sql
var ToolActionPlans string
