package agent

import (
	"context"
	"os"
	"strings"
)

type RuntimeConfig struct {
	Models ModelConfig
}

func RuntimeConfigFromEnv() RuntimeConfig {
	return RuntimeConfig{
		Models: ModelConfig{
			BaseURL:        env("AI_BASE_URL", env("DASHSCOPE_BASE_URL", defaultDashScopeBaseURL)),
			APIKey:         env("DASHSCOPE_API_KEY", env("AI_API_KEY", "")),
			SmallModel:     env("AI_SMALL_MODEL", "qwen3.5-flash"),
			LargeModel:     env("AI_LARGE_MODEL", "qwen3.8-flash"),
			EnableThinking: parseEnvBool(env("AI_ENABLE_THINKING", "false"), false),
		},
	}
}

func env(key string, fallback string) string {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	return value
}

func parseEnvBool(value string, fallback bool) bool {
	switch value {
	case "true", "1", "yes", "on", "enabled":
		return true
	case "false", "0", "no", "off", "disabled":
		return false
	default:
		return fallback
	}
}

const (
	modelRolePlannerRoute       = "planner_route"
	modelRolePlannerGuideIntent = "planner_guide_intent"
	modelRolePlannerNonGuide    = "planner_non_guide_intent"
	modelRoleNeedSummary        = "need_summary"
	modelRoleMemoryRetrieval    = "memory_retrieval"
	modelRoleMemorySummary      = "memory_summary"
	modelRoleFollowups          = "followups"
	modelRoleProductFilter      = "product_filter"
	modelRoleReactGuide         = "react_guide"
	modelRoleReactNonGuide      = "react_non_guide"
	modelRoleReactToolIntent    = "react_tool_intent"
)

func (r *Runtime) modelForRole(ctx context.Context, role string, fallback string) string {
	role = strings.TrimSpace(role)
	if role == "" {
		return fallback
	}
	if r.configs == nil {
		return fallback
	}
	values := r.configs.GetMap(ctx)
	for _, key := range []string{
		"ai.model." + role,
		"agent.model." + role,
	} {
		if value := strings.TrimSpace(values[key]); value != "" {
			return value
		}
	}
	return fallback
}

func (r *Runtime) answerModelForPlan(ctx context.Context, plan runPlan) string {
	if isToolIntent(plan.Intent) {
		return r.modelForRole(ctx, modelRoleReactToolIntent, r.llm.SmallModel())
	}
	if plan.Route == "non_guide" {
		return r.modelForRole(ctx, modelRoleReactNonGuide, r.llm.SmallModel())
	}
	return r.modelForRole(ctx, modelRoleReactGuide, r.llm.LargeModel())
}
