package agent

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/modelbudget"
)

func (c *LLMClient) modelCall(ctx context.Context, model string, messages []ChatMessage, temperature float64, stream bool, onDelta func(string) error) (string, error) {
	config := c.Config()
	call, hasCall := ctx.Value(budgetCallKey{}).(budgetCall)
	if hasCall && call.snapshot != nil {
		config = *call.snapshot
	}
	if strings.TrimSpace(config.APIKey) == "" {
		return "", &LLMError{Code: "model_disabled", Category: "disabled"}
	}
	if model == "" {
		model = config.SmallModel
	}
	if !hasCall {
		call = budgetCall{role: "unspecified", modelSource: "caller/model_config", policySource: "ModelConfig.BudgetPolicy/default_observe", rawPolicy: config.BudgetPolicy, rawContextPolicy: config.ContextPolicy, contextSource: "ModelConfig.ContextPolicy/default_disabled"}
	}
	contextPolicy := modelbudget.ParseContext(call.rawContextPolicy)
	if config.TokenCounter != nil {
		selected := config.TokenCounter(strings.TrimRight(config.BaseURL, "/")+"/chat/completions", model, config.EnableThinking)
		config.TokenCounter = func(string, string, bool) modelbudget.Counter { return selected }
	}
	// Freeze the HTTP client, model config, policy, adapter and original timeout once.
	client := *c.http
	timeout := client.Timeout
	if config.RequestTimeout > 0 && (timeout <= 0 || config.RequestTimeout < timeout) {
		timeout = config.RequestTimeout
	}
	if contextPolicy.MaxCallMS > 0 && (timeout <= 0 || time.Duration(contextPolicy.MaxCallMS)*time.Millisecond < timeout) {
		timeout = time.Duration(contextPolicy.MaxCallMS) * time.Millisecond
	}
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	var executionErr error
	if call.runDeadline != nil && !call.postRunInitial && (contextPolicy.ReduceEnabled || contextPolicy.RecoverEnabled) {
		deadline, err := call.runDeadline(ctx)
		executionErr = err
		if err == nil && !deadline.IsZero() {
			remaining := time.Until(deadline)
			if remaining < timeout {
				timeout = remaining
			}
		}
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	logicalID := newModelCallID()
	reducer := &contextReducer{messages: append([]ChatMessage(nil), messages...)}
	if contextPolicy.ReduceEnabled || contextPolicy.RecoverEnabled {
		reducer = newContextReducer(messages)
	}
	call.originalPromptHash = promptHash(messages)
	call.originalPromptChars = promptChars(messages)
	started := time.Now()
	trigger := "initial"
	for attempt := 1; ; attempt++ {
		attemptStarted := time.Now()
		meta := &modelbudget.ContextTrace{PolicySource: call.contextSource, PolicyHash: modelbudget.Hash(call.rawContextPolicy), ReduceEnabled: contextPolicy.ReduceEnabled, RecoverEnabled: contextPolicy.RecoverEnabled, Trigger: trigger, Decision: "unchanged", TriggerRatio: contextPolicy.TriggerRatio, TargetRatio: contextPolicy.TargetRatio, Changes: []modelbudget.Reduction{}}
		perAttempt := call
		perAttempt.logicalID = logicalID
		perAttempt.attempt = attempt
		perAttempt.contextTrace = meta
		attemptCtx := context.WithValue(ctx, budgetCallKey{}, perAttempt)
		prepare := func(ms []ChatMessage) ([]byte, *modelbudget.Report, func(), error) {
			body := map[string]any{"model": model, "messages": ms, "temperature": temperature, "enable_thinking": config.EnableThinking}
			if call.jsonObjectOutput {
				body["response_format"] = map[string]string{"type": "json_object"}
			}
			if stream {
				body["stream"] = true
			}
			return prepareModelRequest(attemptCtx, config, model, ms, body)
		}
		payload, report, done, callErr := prepare(reducer.messages)
		if report == nil {
			return "", &LLMError{Code: "model_request_invalid", Category: "request_invalid"}
		}
		if contextPolicy.Invalid != "" {
			callErr = &LLMError{Code: contextPolicy.Invalid, Category: "configuration"}
			meta.Decision = "invalid_context_policy"
		}
		check := func() error {
			if executionErr != nil {
				return &LLMError{Code: "run_execution_stopped", Category: "execution_stopped", Cause: executionErr}
			}
			if err := ctx.Err(); err != nil {
				return classifyTransportError(err)
			}
			if call.guard != nil && (!call.postRunInitial || attempt > 1 || report.Sent) && (contextPolicy.ReduceEnabled || contextPolicy.RecoverEnabled) {
				if err := call.guard(ctx); err != nil {
					return &LLMError{Code: "run_execution_stopped", Category: "execution_stopped", Cause: err}
				}
			}
			return nil
		}
		if err := check(); err != nil {
			callErr = err
		}
		// Probe errors caused by enforce overage may be resolved by safe reduction;
		// unknown capabilities never enter this path and remain fail-closed in enforce.
		known := report.AvailableInput != nil
		if contextPolicy.Invalid == "" && known && contextPolicy.ReduceEnabled && (report.Count.Tokens > *report.AvailableInput || (report.Utilization != nil && *report.Utilization >= contextPolicy.TriggerRatio)) && ctx.Err() == nil {
			if err := check(); err == nil {
				goal := int(math.Floor(float64(*report.AvailableInput) * contextPolicy.TargetRatio))
				var changes []modelbudget.Reduction
				var decision string
				payload, report, done, changes, decision = reduceModelRequest(ctx, reducer, prepare, payload, report, done, goal, contextPolicy.MaxReductionSteps)
				meta.Trigger = "budget_threshold"
				meta.Changes = append(meta.Changes, changes...)
				meta.Decision = decision
				callErr = nil
				if err := report.ValidationError(); err != nil {
					callErr = &LLMError{Code: "model_budget_" + report.Status, Category: "local_budget", Cause: err}
				}
				if report.AvailableInput != nil && report.Count.Tokens > *report.AvailableInput {
					callErr = &LLMError{Code: "model_context_required_input_exceeds_budget", Category: "local_budget"}
					meta.Decision = "required_input_exceeds_budget"
				}
			} else {
				callErr = err
			}
		} else if !known && (contextPolicy.ReduceEnabled || contextPolicy.RecoverEnabled) {
			meta.Decision = "capability_unvalidated"
		}
		if err := check(); err != nil {
			callErr = err
		}
		text := ""
		delivered := false
		if callErr == nil {
			if stream {
				callErr = streamModelAttempt(attemptCtx, &client, config, payload, report, func(delta string) error {
					if delta != "" {
						delivered = true
					}
					if onDelta == nil {
						return &LLMError{Code: "content_callback_unavailable", Category: "delivery"}
					}
					return onDelta(delta)
				})
			} else {
				text, callErr = completeModelAttempt(attemptCtx, &client, config, payload, report)
			}
		}
		meta.ContentDelivered = delivered
		outcome := func() {
			meta.AttemptDurationMS = time.Since(attemptStarted).Milliseconds()
			meta.LogicalElapsedMS = time.Since(started).Milliseconds()
			var typed *LLMError
			if errors.As(callErr, &typed) {
				meta.HTTPStatus = typed.HTTPStatus
				meta.ErrorCategory = typed.Category
				meta.ProviderCode = typed.ProviderCode
				meta.ProviderType = typed.ProviderType
				meta.ErrorAdapter = typed.Adapter
				meta.ErrorSource = typed.Source
				if meta.ErrorCategory == "" {
					switch {
					case strings.HasPrefix(typed.Code, "model_budget"):
						meta.ErrorCategory = "local_budget"
					case typed.Code == "upstream_length":
						meta.ErrorCategory = "output_length"
					default:
						meta.ErrorCategory = "protocol_or_stream_error"
					}
				}
			} else if callErr != nil {
				meta.ErrorCategory = "protocol_or_delivery_error"
			}
			done()
		}
		if callErr == nil {
			if meta.Decision == "unchanged" {
				meta.Decision = "completed"
			}
			outcome()
			return text, nil
		}
		var upstream *LLMError
		eligibleError := errors.As(callErr, &upstream) && upstream.Category == "input_context_exceeded"
		switch {
		case !eligibleError: // Includes local budget refusal, output length and delivery failures.
		case !contextPolicy.RecoverEnabled:
			meta.Decision = "recovery_disabled"
		case delivered:
			meta.Decision = "content_already_delivered"
		case report.AvailableInput == nil:
			meta.Decision = "capability_unvalidated"
		case attempt > contextPolicy.MaxRetries:
			meta.Decision = "retry_limit"
		default:
			if err := check(); err != nil {
				callErr = err
				meta.Decision = "execution_stopped"
				outcome()
				return "", callErr
			}
			goal := int(math.Floor(float64(report.Count.Tokens) * contextPolicy.RecoveryRatio))
			budgetGoal := int(math.Floor(float64(*report.AvailableInput) * contextPolicy.TargetRatio))
			if budgetGoal < goal {
				goal = budgetGoal
			}
			_, reduced, _, changes, decision := reduceModelRequest(ctx, reducer, prepare, payload, report, done, goal, contextPolicy.MaxReductionSteps)
			meta.Changes = append(meta.Changes, changes...)
			if err := check(); err != nil {
				callErr = err
				meta.Decision = "execution_stopped"
				outcome()
				return "", callErr
			}
			if reduced.RequestBytes < report.RequestBytes && reduced.Count.Tokens < report.Count.Tokens && reduced.RequestHash != report.RequestHash && reduced.ValidationError() == nil && reduced.AvailableInput != nil && reduced.Count.Tokens <= *reduced.AvailableInput {
				meta.Decision = "retry_scheduled"
				outcome()
				trigger = "provider_input_context_exceeded"
				continue
			}
			meta.Decision = "no_safe_reduction:" + decision
			if reduced.AvailableInput != nil && reduced.Count.Tokens > *reduced.AvailableInput {
				meta.Decision = "recovery_exceeds_known_budget"
			}
		}
		outcome()
		return "", callErr
	}
}

type modelPrepare func([]ChatMessage) ([]byte, *modelbudget.Report, func(), error)

func reduceModelRequest(ctx context.Context, reducer *contextReducer, prepare modelPrepare, payload []byte, report *modelbudget.Report, done func(), goal, maxSteps int) ([]byte, *modelbudget.Report, func(), []modelbudget.Reduction, string) {
	changes := []modelbudget.Reduction{}
	for step := 0; step < maxSteps; step++ {
		if ctx.Err() != nil {
			return payload, report, done, changes, "deadline_or_cancel"
		}
		if report.Count.Tokens <= goal {
			return payload, report, done, changes, "target_satisfied"
		}
		proposal, ok := reducer.next()
		if !ok {
			return payload, report, done, changes, "no_safe_space"
		}
		nextPayload, nextReport, nextDone, _ := prepare(proposal.messages)
		if nextReport == nil || nextReport.RequestBytes >= report.RequestBytes || nextReport.Count.Tokens > report.Count.Tokens {
			continue
		}
		changes = append(changes, modelbudget.Reduction{Strategy: proposal.strategy, MessageIndex: proposal.index, JSONPointer: proposal.pointer, BeforeTokens: report.Count.Tokens, AfterTokens: nextReport.Count.Tokens, BeforeBytes: report.RequestBytes, AfterBytes: nextReport.RequestBytes, BeforeHash: report.RequestHash, AfterHash: nextReport.RequestHash})
		reducer.accept(proposal)
		payload, report, done = nextPayload, nextReport, nextDone
	}
	return payload, report, done, changes, "reduction_step_limit"
}
