package main

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/zaawi/llm-router/ai-control/internal/config"
	"github.com/zaawi/llm-router/ai-control/internal/db"
	"github.com/zaawi/llm-router/ai-control/internal/httpapi"
	"github.com/zaawi/llm-router/ai-control/internal/litellm"
	"github.com/zaawi/llm-router/ai-control/internal/opencode"
	"github.com/zaawi/llm-router/ai-control/internal/runtimecfg"
	"github.com/zaawi/llm-router/ai-control/internal/scheduler"
	"github.com/zaawi/llm-router/ai-control/internal/transport"
)

func main() {
	c, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	pool, err := sql.Open("pgx", c.Database)
	if err != nil {
		log.Fatal("invalid database configuration")
	}
	defer pool.Close()
	pool.SetMaxOpenConns(12)
	store := db.Store{DB: pool}
	if err := store.WaitReady(ctx); err != nil {
		if ctx.Err() != nil {
			return
		}
		log.Fatal("database unavailable")
	}
	initCtx, stop := context.WithTimeout(ctx, 30*time.Second)
	if store.Migrate(initCtx, c.Free) != nil {
		log.Fatal("database migration failed")
	}
	if _, err = pool.ExecContext(initCtx, "UPDATE ai_task_runs SET status='interrupted',finished_at=now() WHERE status='running'"); err != nil {
		log.Fatal("run recovery failed")
	}
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		if runtimecfg.Bootstrap(initCtx, store) != nil {
			log.Fatal("runtime bootstrap failed")
		}
	}
	stop()
	s := &scheduler.Scheduler{
		Store: store,
		Router: scheduler.Router{
			Local:   litellm.Client{Base: config.Local},
			Gateway: litellm.Client{Base: config.Gateway, Key: c.Inference},
			Agent:   opencode.Client{Base: config.Agent, Auth: transport.Auth{User: c.Username, Password: c.Password}},
			Token:   c.Token,
		},
	}
	server := http.Server{
		Addr:              ":8080",
		Handler:           httpapi.New(c.Token, s),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16384,
	}
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	go func() {
		if err := server.ListenAndServe(); err != http.ErrServerClosed {
			log.Fatal("API listener failed")
		}
	}()
	<-ctx.Done()
	shutdown, end := context.WithTimeout(context.Background(), 12*time.Second)
	defer end()
	_ = server.Shutdown(shutdown)
	<-done
}
