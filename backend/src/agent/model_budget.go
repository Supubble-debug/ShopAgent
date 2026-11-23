package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/modelbudget"
)

type budgetCallKey struct{}
type budgetCall struct {
	role, modelSource, policySource, rawPolicy string
	observe                                    func(modelbudget.Report)
	rawContextPolicy, contextSource            string
	snapshot                                   *ModelConfig
	guard                                      func(context.Context) error
	runDeadline                                func(context.Context) (time.Time, error)
	originalPromptHash                         string
	originalPromptChars                        int
	postRunInitial                             bool
	jsonObjectOutput                           bool
	logicalID                                  string
	attempt                                    int
	contextTrace                               *modelbudget.ContextTrace
}

func (r *Runtime) budgetContext(ctx context.Context, run domain.AgentRun, role, model string) context.Context {
	values := map[string]string{}
	if r.configs != nil {
		values = r.configs.GetMap(ctx)
	}
	config := r.llm.Config()
	source := "caller/model_selection_source_unknown"
	fallbackModel, fallbackSource := config.SmallModel, config.SmallModelSource
	if role == modelRoleReactGuide {
		fallbackModel, fallbackSource = config.LargeModel, config.LargeModelSource
	}
	if model == "" {
		source = config.SmallModelSource
	} else if model == fallbackModel {
		source = fallbackSource
	}
	for _, key := range []string{"ai.model." + role, "agent.model." + role} {
		if v := strings.TrimSpace(values[key]); v != "" {
			if v == model {
				source = key
			} else {
				source = "caller/role_config_changed_since_selection"
			}
			break
		}
	}

	raw := config.BudgetPolicy
	policySource := "runtime.models.budget_policy/default_observe"
	if v := strings.TrimSpace(values["ai.budget.policy"]); v != "" {
		raw = v
		policySource = "ai.budget.policy"
	}
	contextRaw := config.ContextPolicy
	contextSource := "runtime.models.context_policy/default_disabled"
	if value := strings.TrimSpace(values["ai.context.policy"]); value != "" {
		contextRaw = value
		contextSource = "ai.context.policy"
	}
	guard := func(check context.Context) error {
		if run.RunID == "" || r.store == nil {
			return nil
		}
		if checker, ok := r.store.(interface {
			CheckRunExecution(context.Context, string, string) error
		}); ok {
			return checker.CheckRunExecution(check, run.AccountID, run.RunID)
		}
		if r.store.IsRunCanceled(check, run.RunID) {
			return context.Canceled
		}
		return nil
	}
	runDeadline := func(check context.Context) (time.Time, error) {
		if run.RunID != "" {
			if checker, ok := r.store.(interface {
				RunExecutionDeadline(context.Context, string, string) (time.Time, error)
			}); ok {
				return checker.RunExecutionDeadline(check, run.AccountID, run.RunID)
			}
		}
		return time.Time{}, nil
	}

	started := time.Now()
	return context.WithValue(ctx, budgetCallKey{}, budgetCall{role: role, modelSource: source, policySource: policySource, rawPolicy: raw, rawContextPolicy: contextRaw, contextSource: contextSource, snapshot: &config, guard: guard, runDeadline: runDeadline, postRunInitial: role == modelRoleMemorySummary, observe: func(report modelbudget.Report) {
		// The report has no request text, response text, endpoint credentials or API key.
		data, _ := json.Marshal(report)
		var safe map[string]any
		_ = json.Unmarshal([]byte(redactTraceText(string(data))), &safe)
		if run.RunID == "" {
			// Suggestions and standalone intent classification have no persisted AgentRun.
			if r.logger != nil {
				r.logger.Info("model budget trace", "budget", safe)
			}
			return
		}
		status := "observed"
		if report.Context != nil && report.Context.ErrorCategory != "" {
			status = "failed"
		}
		if report.Mode == "enforce" && report.ValidationError() != nil {
			status = "blocked"
		}
		traceCtx := ctx
		if ctx.Err() != nil {
			var stop context.CancelFunc
			traceCtx, stop = context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer stop()
		}
		r.trace(traceCtx, run, "model.budget", "llm_budget", report.Model, status, time.Since(started).Milliseconds(), "", map[string]any{"budget": safe, "prompt_chars": report.PromptChars})
	}})
}
func (r *Runtime) completeForRole(ctx context.Context, run domain.AgentRun, role, model string, messages []ChatMessage, temperature float64) (string, error) {
	return r.llm.Complete(r.budgetContext(ctx, run, role, model), model, messages, temperature)
}
func (r *Runtime) streamForRole(ctx context.Context, run domain.AgentRun, role, model string, messages []ChatMessage, temperature float64, onDelta func(string) error) error {
	return r.llm.Stream(r.budgetContext(ctx, run, role, model), model, messages, temperature, onDelta)
}
func reactBudgetRole(plan runPlan) string {
	if isToolIntent(plan.Intent) {
		return modelRoleReactToolIntent
	}
	if plan.Route == "non_guide" {
		return modelRoleReactNonGuide
	}
	return modelRoleReactGuide
}

// prepareModelRequest is shared by Complete and Stream and runs after the final
// messages (including any new observation) have been assembled. It never edits them.
func prepareModelRequest(ctx context.Context, config ModelConfig, model string, messages []ChatMessage, body map[string]any) ([]byte, *modelbudget.Report, func(), error) {
	call, ok := ctx.Value(budgetCallKey{}).(budgetCall)
	if !ok {
		call = budgetCall{role: "unspecified", modelSource: "caller/model_config", policySource: "ModelConfig.BudgetPolicy/default_observe", rawPolicy: config.BudgetPolicy}
	}
	policy := modelbudget.Parse(call.rawPolicy)
	endpoint := strings.TrimRight(config.BaseURL, "/") + "/chat/completions"
	// Apply the output cap only after complete evidence validation, in explicit enforce mode.
	// Count the resulting final serialized payload, including this parameter.
	probe, _ := json.Marshal(body)
	counter := modelbudget.Counter(modelbudget.ByteCounter{Messages: len(messages)})
	if config.TokenCounter != nil {
		if adapted := config.TokenCounter(endpoint, model, config.EnableThinking); adapted != nil {
			counter = modelbudget.PreferredCounter{Primary: adapted, Fallback: counter}
		}
	}
	report := modelbudget.Evaluate(policy, endpoint, model, call.role, config.EnableThinking, probe, counter)
	if policy.Mode == "enforce" && (report.Status == "within_budget_estimate" || report.Status == "over_budget") {
		body[report.Capability.OutputParameter] = report.OutputReserve
	}
	if policy.RequestStreamUsage && body["stream"] == true && report.Capability != nil && report.Capability.StreamUsageSource != "" && (report.Status == "within_budget_estimate" || report.Status == "over_budget") {
		body["stream_options"] = map[string]bool{"include_usage": true}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, nil, func() {}, err
	}
	final := modelbudget.Evaluate(policy, endpoint, model, call.role, config.EnableThinking, payload, counter)
	final.OriginalPromptHash = call.originalPromptHash
	final.OriginalPromptChars = call.originalPromptChars
	if final.OriginalPromptHash == "" {
		final.OriginalPromptHash = promptHash(messages)
		final.OriginalPromptChars = promptChars(messages)
	}
	final.Temperature, _ = body["temperature"].(float64)
	final.LogicalCallID = call.logicalID
	final.Attempt = call.attempt
	if final.Attempt == 0 {
		final.Attempt = 1
	}
	final.RetryCount = final.Attempt - 1
	final.Context = call.contextTrace
	final.ModelConfigSource = call.modelSource
	final.EndpointConfigSource = config.EndpointSource
	final.PolicySource = call.policySource
	final.PolicyHash = modelbudget.Hash(call.rawPolicy)
	final.PromptChars = promptChars(messages)
	final.PromptHash = promptHash(messages)
	final.RequestHash = modelbudget.Hash(string(payload))

	final.CallID = newModelCallID()
	if final.LogicalCallID == "" {
		final.LogicalCallID = final.CallID
	}
	final.Stream = body["stream"] == true
	final.StreamUsageRequested = body["stream_options"] != nil
	if final.Capability != nil && body[final.Capability.OutputParameter] != nil {
		final.OutputParameterApplied = final.Capability.OutputParameter
	}
	// No raw endpoint URL in traces, even for URLs containing credentials/query strings.
	if final.Capability != nil {
		final.Capability.Endpoint = final.EndpointID
	}
	report = final
	done := func() {
		if call.observe != nil {
			call.observe(report)
		}
	}
	return payload, &report, done, func() error {
		if e := report.ValidationError(); e != nil {
			return &LLMError{Code: fmt.Sprintf("model_budget_%s", report.Status), Cause: e}
		}
		return nil
	}()
}

// Telemetry must never change content decoding or stream completion semantics.
// Invalid/missing metadata is unavailable, while the existing protocol parser
// independently decides whether the model response itself is valid.
func observeModelResponseMetadata(report *modelbudget.Report, payload []byte) {
	var metadata struct {
		Model json.RawMessage `json:"model"`
		Usage json.RawMessage `json:"usage"`
	}
	if json.Unmarshal(payload, &metadata) != nil {
		return
	}
	var model *string
	if len(metadata.Model) > 0 && json.Unmarshal(metadata.Model, &model) == nil && model != nil {
		report.ResponseModel = model
	}
	var usage *modelbudget.Usage
	if len(metadata.Usage) > 0 && json.Unmarshal(metadata.Usage, &usage) == nil {
		report.SetUsage(usage)
	}
}

func newModelCallID() string {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err == nil {
		return hex.EncodeToString(id)
	}
	return fmt.Sprintf("call-%d", time.Now().UnixNano())
}
