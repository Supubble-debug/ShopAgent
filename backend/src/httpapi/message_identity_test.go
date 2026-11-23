package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/internal/generationmock"
	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/agent"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func TestMessageIdentityLostResponseAndRunCreationGapMySQL(t *testing.T) {
	for _, scenario := range []string{"lost_response", "gap", "concurrent"} {
		t.Run(scenario, func(t *testing.T) {
			db := ragtest.Open(t)
			st := store.NewMySQLStore(db)
			ctx := context.Background()
			if e := st.MigrateToolOperations(ctx); e != nil {
				t.Fatal(e)
			}
			if e := st.MigrateOrderDiscounts(ctx); e != nil {
				t.Fatal(e)
			}
			center := configcenter.NewMemoryCenter([]domain.AppConfig{{ConfigKey: "memory.enabled", ConfigValue: "false"}})
			mock := httptest.NewServer(generationmock.Handler("fixed_action"))
			defer mock.Close()
			rt := agent.NewRuntime(st, center, slog.New(slog.NewTextHandler(io.Discard, nil)), agent.RuntimeConfig{Models: agent.ModelConfig{APIKey: "local-test", BaseURL: mock.URL}})
			server := NewServer(st, center, rt, slog.New(slog.NewTextHandler(io.Discard, nil)))
			session, e := st.CreateSession(ctx, "acct_user_001", "message retry")
			if e != nil {
				t.Fatal(e)
			}
			content := "把 p_mouse_001 加入购物车"
			if scenario == "gap" {
				if _, _, e = st.CreateUserMessage(ctx, domain.UserMessage{AccountID: "acct_user_001", SessionID: session.SessionID, ClientMessageID: "client_stable", Content: content}); e != nil {
					t.Fatal(e)
				}
			}
			invoke := func(raw string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, "/api/v1/agent/sessions/"+session.SessionID+"/messages:stream", strings.NewReader(raw))
				req = req.WithContext(context.WithValue(ctx, accountKey, domain.Account{AccountID: "acct_user_001", Role: domain.AccountRoleUser}))
				w := httptest.NewRecorder()
				server.handleAgentSessionAction(w, req)
				return w
			}
			raw := `{"content":"` + content + `","client_message_id":"client_stable"}`
			if scenario == "concurrent" {
				var wg sync.WaitGroup
				for i := 0; i < 8; i++ {
					wg.Add(1)
					go func() {
						defer wg.Done()
						w := invoke(raw)
						if w.Code != 200 {
							t.Error(w.Body.String())
						}
					}()
				}
				wg.Wait()
			} else {
				first := invoke(raw)
				if first.Code != 200 {
					t.Fatal(first.Body.String())
				}
			}
			replay := invoke(raw)
			if !strings.Contains(replay.Body.String(), "message_start") || !strings.Contains(replay.Body.String(), "cart_state") {
				t.Fatal("retry must recover full original result", replay.Body.String())
			}
			for _, tc := range []struct {
				table string
				want  int
			}{{"user_messages", 1}, {"agent_runs", 1}, {"agent_tool_operation_results", 1}} {
				var n int
				if e = db.QueryRow("SELECT COUNT(*) FROM " + tc.table).Scan(&n); e != nil || n != tc.want {
					t.Fatal(tc.table, n, e)
				}
			}
			var qty int
			if e = db.QueryRow(`SELECT quantity FROM cart_items WHERE account_id='acct_user_001' AND product_id='p_mouse_001'`).Scan(&qty); e != nil || qty != 1 {
				t.Fatal("duplicate execution", qty, e)
			}
			conflict := invoke(`{"content":"把 p_mouse_001 加入购物车两件","client_message_id":"client_stable"}`)
			if conflict.Code != 409 {
				t.Fatal("same ID different request must conflict", conflict.Code, conflict.Body.String())
			}
			missing := invoke(`{"content":"把 p_mouse_001 加入购物车"}`)
			if missing.Code != 400 {
				t.Fatal("missing identity must fail before new message", missing.Code)
			}
			var n int
			if e = db.QueryRow(`SELECT COUNT(*) FROM user_messages`).Scan(&n); e != nil || n != 1 {
				t.Fatal(n, e)
			}
		})
	}
}

func TestMessageIdentityStoreRejectsMissingAndConflictingAttachmentMySQL(t *testing.T) {
	db := ragtest.Open(t)
	st := store.NewMySQLStore(db)
	ctx := context.Background()
	input := domain.UserMessage{AccountID: "acct_user_001", SessionID: "s_identity", Content: "message"}
	if _, _, e := st.CreateUserMessage(ctx, input); e == nil {
		t.Fatal("missing client ID accepted")
	}
	input.ClientMessageID = "identity"
	first, created, e := st.CreateUserMessage(ctx, input)
	if e != nil || !created {
		t.Fatal(e)
	}
	input.Attachments = []domain.Attachment{}
	again, created, e := st.CreateUserMessage(ctx, input)
	if e != nil || created || again.MessageID != first.MessageID {
		t.Fatal(e)
	}
	input.Attachments = []domain.Attachment{{FileID: "file_changed"}}
	if _, _, e = st.CreateUserMessage(ctx, input); e == nil {
		t.Fatal("changed attachments accepted under old identity")
	}
	// Identity fields never accept values that MySQL would truncate.
	input.ClientMessageID = strings.Repeat("x", 129)
	if _, _, e = st.CreateUserMessage(ctx, input); e == nil {
		t.Fatal("overlong identity accepted")
	}
}
