// Standalone local fault demo. Never imported by the normal API.
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"github.com/LYP-leo/xzxg-shop/backend/internal/generationmock"
	"github.com/LYP-leo/xzxg-shop/backend/src/agent"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/httpapi"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
	_ "github.com/go-sql-driver/mysql"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() {
	scenario := flag.String("scenario", "normal", "normal | timeout | read_error")
	socket := flag.String("socket", "", "isolated generation-demo/mysql.sock")
	flag.Parse()
	if *scenario != "normal" && *scenario != "timeout" && *scenario != "read_error" {
		panic("invalid_demo_scenario")
	}
	if !strings.HasSuffix(*socket, "/.local/run/generation-demo/mysql.sock") {
		panic("dedicated_demo_socket_required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	admin, err := sql.Open("mysql", "root@unix("+*socket+")/?parseTime=true")
	must(err)
	_, err = admin.ExecContext(ctx, "CREATE DATABASE IF NOT EXISTS generation_demo_local CHARACTER SET utf8mb4")
	must(err)
	admin.Close()
	st, err := store.OpenMySQL(ctx, "root@unix("+*socket+")/generation_demo_local?parseTime=true")
	must(err)
	defer st.Close()
	must(st.Migrate(ctx))
	configs := []domain.AppConfig{{ConfigKey: "memory.enabled", ConfigValue: "false"}, {ConfigKey: "vector.enabled", ConfigValue: "false"}}
	for role, model := range map[string]string{"planner_route": "test-route", "planner_guide_intent": "test-guide", "react_guide": "test-main", "need_summary": "test-summary", "followups": "test-followups"} {
		configs = append(configs, domain.AppConfig{ConfigKey: "ai.model." + role, ConfigValue: model})
	}
	center := configcenter.NewMemoryCenter(configs)
	logger := slog.Default()
	rt := agent.NewRuntime(st, center, logger, agent.RuntimeConfig{Models: agent.ModelConfig{BaseURL: "http://127.0.0.1:19082", APIKey: "isolated-demo-only", RequestTimeout: time.Second}})
	model := &http.Server{Addr: "127.0.0.1:19082", Handler: generationmock.Handler(*scenario)}
	api := &http.Server{Addr: "127.0.0.1:18082", Handler: httpapi.NewServer(st, center, rt, logger).Routes()}
	go func() {
		if err := model.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("demo model failed", "error", err)
			stop()
		}
	}()
	go func() {
		if err := api.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("demo API failed", "error", err)
			stop()
		}
	}()
	fmt.Printf("隔离演示 scenario=%s API=http://127.0.0.1:18082/api/v1，模拟模型19082，无真实供应商调用。Ctrl-C停止API，资料和结果保留。\n", *scenario)
	<-ctx.Done()
	clean, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	api.Shutdown(clean)
	model.Shutdown(clean)
}
func must(err error) {
	if err != nil {
		panic(err)
	}
}
