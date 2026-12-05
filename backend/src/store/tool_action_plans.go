package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	mysql "github.com/go-sql-driver/mysql"
)

func actionID(prefix string) (string, error) {
	var b [16]byte
	_, err := rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:]), err
}

func lockOperationRun(ctx context.Context, tx *sql.Tx, account, run string) error {
	if account == "" || run == "" || strings.TrimSpace(account) != account || strings.TrimSpace(run) != run || utf8.RuneCountInString(account) > 64 || utf8.RuneCountInString(run) > 64 {
		return operationError("", "operation_identity_invalid", "必须提供当前账号及 Run 身份")
	}
	var owner string
	err := tx.QueryRowContext(ctx, `SELECT account_id FROM agent_runs WHERE run_id=? FOR UPDATE`, run).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && owner != account) {
		return operationError("", "operation_identity_invalid", "Run 不存在或不属于当前账号")
	}
	if err != nil {
		var me *mysql.MySQLError
		if ctx.Err() != nil || (errors.As(err, &me) && me.Number == 1205) {
			return operationError("", "operation_waiting", "动作分配仍在等待；沿用当前 Run/目标/计划请求恢复")
		}
		return operationError("", "operation_retryable", "暂时无法读取或锁定 Run；沿用原身份重试")
	}
	return nil
}

func readActionPlan(ctx context.Context, tx *sql.Tx, account, run string) (domain.ToolActionPlan, error) {
	var p domain.ToolActionPlan
	var raw []byte
	var retired sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT plan_json,retired_at FROM agent_tool_action_plans WHERE account_id=? AND run_id=?`, account, run).Scan(&raw, &retired)
	if err != nil {
		return p, err
	}
	if retired.Valid {
		return p, operationError("", "operation_expired", "动作计划已退役，禁止重新分配")
	}
	bad := json.Unmarshal(raw, &p) != nil || p.Version != 1 || p.RunID != run || p.PlanID == "" || p.TargetID == "" || len(p.Actions) < 1 || len(p.Actions) > 2
	if p.Mode == "merged" {
		bad = bad || len(p.Actions) != 1
	} else if p.Mode == "sequential" {
		bad = bad || len(p.Actions) != 2
	} else {
		bad = true
	}
	seen := map[string]bool{}
	for i, a := range p.Actions {
		expectedDep := ""
		if i > 0 {
			expectedDep = p.Actions[i-1].ActionRef
		}
		if !strings.HasPrefix(a.ActionRef, "act_") || !strings.HasPrefix(a.OperationID, "op_") || seen[a.ActionRef] || a.Tool != "update_cart_item" || a.RequestHash != operationHash(a.RequestJSON) || a.DependsOn != expectedDep {
			bad = true
		}
		seen[a.ActionRef] = true
	}
	if bad {
		return p, operationError("", "operation_result_unavailable", "动作计划版本不支持或损坏，禁止重新分配")
	}

	return p, nil
}

// Called while holding the Run row lock, shared by legacy identity allocation.
// The immutable plan and every operation binding commit before business execution.
func (s *MySQLStore) createCartPlanTx(ctx context.Context, tx *sql.Tx, account, run, cartID, mode string) (domain.ToolActionPlan, error) {
	probe := domain.ToolWriteRequest{Tool: "update_cart_item", CartItemID: cartID}
	n := 1
	probe.UpdateQuantity = &n
	if _, _, err := probe.Canonical(); err != nil || (mode != "" && mode != "merged" && mode != "sequential") {
		return domain.ToolActionPlan{}, operationError("", "invalid_operation_request", "计划目标或 mode 非法")
	}
	p, err := readActionPlan(ctx, tx, account, run)
	if err == nil {
		if p.TargetID != cartID || (mode != "" && p.Mode != mode) {
			return p, operationError("", "action_plan_conflict", "本 Run 已绑定另一目标或分解方式；禁止追加或替换计划")
		}
		return p, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return p, err
	}
	if mode == "" {
		mode = "merged"
	}
	var text string
	err = tx.QueryRowContext(ctx, `SELECT m.content FROM agent_runs r JOIN user_messages m ON m.message_id=r.message_id AND m.account_id=r.account_id WHERE r.run_id=? AND r.account_id=?`, run, account).Scan(&text)
	if err != nil {
		return p, operationError("", "action_clarification_required", "缺少可核验的持久化用户消息，不能分配多个动作")
	}
	compiled, err := compileCartActions(text, cartID, mode)
	if err != nil {
		return p, err
	}
	// Exact identifiers/name/category or an exact name substring, unique within
	// this account's cart. Never let a model map one authorization to many rows.
	rows, err := tx.QueryContext(ctx, `SELECT ci.cart_item_id,ci.product_id,p.name,COALESCE(c.name,'') FROM cart_items ci JOIN products p ON p.product_id=ci.product_id LEFT JOIN categories c ON c.category_id=p.category_id WHERE ci.account_id=?`, account)
	if err != nil {
		return p, err
	}
	found := ""
	matches := 0
	for rows.Next() {
		var id, product, name, category string
		if err = rows.Scan(&id, &product, &name, &category); err != nil {
			rows.Close()
			return p, err
		}
		target := compiled.target
		if target == id || target == product || target == name || target == category || (len([]rune(target)) >= 2 && strings.Contains(name, target)) {
			found = id
			matches++
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return p, err
	}
	if matches != 1 || found != cartID {
		return p, operationError("", "action_clarification_required", "原始消息目标在当前购物车不唯一或与参数不符，请明确购物车项")
	}
	// Do not migrate an already bound old action to a fresh namespace.
	_, slot, _ := probe.Canonical()
	var old string
	err = tx.QueryRowContext(ctx, `SELECT operation_id FROM agent_tool_operations WHERE account_id=? AND run_id=? AND tool='update_cart_item' AND intent_slot=?`, account, run, slot).Scan(&old)
	if err == nil {
		return p, operationError(old, "action_plan_conflict", "该目标已有旧操作绑定；只能恢复旧结果，禁止另建计划重复执行")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return p, err
	}
	planID, err := actionID("plan_")
	if err != nil {
		return p, err
	}
	p = domain.ToolActionPlan{Version: 1, PlanID: planID, RunID: run, TargetID: cartID, Mode: mode}
	for _, req := range compiled.requests {
		ref, e := actionID("act_")
		if e != nil {
			return p, e
		}
		id, e := actionID("op_")
		if e != nil {
			return p, e
		}
		raw, _, e := req.Canonical()
		if e != nil {
			return p, e
		}
		action := domain.ToolAction{ActionRef: ref, OperationID: id, Tool: req.Tool, RequestJSON: raw, RequestHash: operationHash(raw)}
		if len(p.Actions) > 0 {
			action.DependsOn = p.Actions[len(p.Actions)-1].ActionRef
		}
		p.Actions = append(p.Actions, action)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return p, err
	}
	// Unique INSERT is the durable allocation claim; the Run lock also serializes
	// legacy preparation. No business mutation occurs in this transaction.
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_tool_action_plans(account_id,run_id,plan_id,target_id,mode,source_hash,plan_json) VALUES(?,?,?,?,?,?,?)`, account, run, planID, cartID, mode, operationHash(text), string(raw))
	if err != nil {
		return p, err
	}
	for i, a := range p.Actions {
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_tool_operations(account_id,operation_id,run_id,tool,intent_slot,request_hash,request_json) VALUES(?,?,?,?,?,?,?)`, account, a.OperationID, run, a.Tool, "action/"+a.ActionRef, a.RequestHash, a.RequestJSON)
		if err != nil {
			return p, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_tool_actions(account_id,action_ref,run_id,operation_id,action_index,depends_on) VALUES(?,?,?,?,?,?)`, account, a.ActionRef, run, a.OperationID, i, a.DependsOn)
		if err != nil {
			return p, err
		}
	}
	return p, nil
}

func (s *MySQLStore) PlanCartUpdates(ctx context.Context, account, run, cartID, mode string) (domain.ToolActionPlan, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.ToolActionPlan{}, err
	}
	defer tx.Rollback()
	if err = lockOperationRun(ctx, tx, account, run); err != nil {
		return domain.ToolActionPlan{}, err
	}
	p, err := s.createCartPlanTx(ctx, tx, account, run, cartID, mode)
	if err != nil {
		return p, err
	}
	if err = tx.Commit(); err != nil {
		return p, operationError("", "operation_identity_uncertain", "计划保存尚未确认；使用相同 Run/目标/mode 恢复，不要另建计划")
	}
	return p, nil
}

func hydrateAction(ctx context.Context, tx *sql.Tx, op *domain.ToolOperation) error {
	// Ignore caller supplied dependency metadata; only persisted relationships count.
	op.ActionRef = ""
	op.DependsOn = ""
	err := tx.QueryRowContext(ctx, `SELECT action_ref,depends_on FROM agent_tool_actions WHERE account_id=? AND operation_id=? AND run_id=?`, op.AccountID, op.OperationID, op.RunID).Scan(&op.ActionRef, &op.DependsOn)
	if errors.Is(err, sql.ErrNoRows) {
		var slot string
		if e := tx.QueryRowContext(ctx, `SELECT intent_slot FROM agent_tool_operations WHERE account_id=? AND operation_id=?`, op.AccountID, op.OperationID).Scan(&slot); e != nil {
			return e
		}
		if strings.HasPrefix(slot, "action/") {
			return operationError(op.OperationID, "operation_result_unavailable", "动作关联丢失，禁止作为旧操作执行")
		}
		return nil
	}
	if err != nil {
		return err
	}
	p, err := readActionPlan(ctx, tx, op.AccountID, op.RunID)
	if err != nil {
		return err
	}
	for _, a := range p.Actions {
		if a.ActionRef == op.ActionRef && a.OperationID == op.OperationID && a.Tool == op.Request.Tool && a.RequestJSON == op.RequestJSON && a.RequestHash == op.RequestHash && a.DependsOn == op.DependsOn {
			return nil
		}
	}
	return operationError(op.OperationID, "operation_result_unavailable", "动作关联与持久化计划不一致；禁止重新执行")
}

func (s *MySQLStore) confirmAction(ctx context.Context, op domain.ToolOperation) error {
	if op.ActionRef == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE agent_tool_actions SET confirmed_at=COALESCE(confirmed_at,NOW(6)) WHERE account_id=? AND action_ref=? AND operation_id=?`, op.AccountID, op.ActionRef, op.OperationID)
	if err != nil {
		return operationError(op.OperationID, "operation_commit_unknown", "成功结果已保存，但依赖确认失败；沿用本动作恢复结果，不分配新身份")
	}
	return nil
}

func checkActionDependency(ctx context.Context, tx *sql.Tx, op domain.ToolOperation) error {
	if op.DependsOn == "" {
		return nil
	}
	var confirmed sql.NullTime
	var version int
	var raw []byte
	var tool string
	err := tx.QueryRowContext(ctx, `SELECT a.confirmed_at,COALESCE(r.result_version,0),r.result_json,o.tool FROM agent_tool_actions a JOIN agent_tool_operations o ON o.account_id=a.account_id AND o.operation_id=a.operation_id LEFT JOIN agent_tool_operation_results r ON r.account_id=a.account_id AND r.operation_id=a.operation_id WHERE a.account_id=? AND a.run_id=? AND a.action_ref=? FOR SHARE`, op.AccountID, op.RunID, op.DependsOn).Scan(&confirmed, &version, &raw, &tool)
	var snapshot domain.ToolOperationSnapshot
	if err != nil || !confirmed.Valid || version != 1 || json.Unmarshal(raw, &snapshot) != nil || !validOperationSnapshot(snapshot, tool) {
		return operationError(op.OperationID, "action_dependency_pending", "前置动作未成功确认；先以其原 action_ref 恢复结果，禁止越过或更换动作身份")
	}
	return nil
}
