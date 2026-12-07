// Command gitopsvc is the skquad gitops service (GP-1): a small
// in-cluster HTTP API that turns governed promote requests into PRs
// against the k3s-cluster GitOps repo, auto-merging only allowlisted
// components. Agents never hold the GitOps credential — this service
// is the single policy point for deploys.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/rossbrigoli/skquad/gitops-service/internal/audit"
	"github.com/rossbrigoli/skquad/gitops-service/internal/authn"
	"github.com/rossbrigoli/skquad/gitops-service/internal/config"
	"github.com/rossbrigoli/skquad/gitops-service/internal/gh"
	"github.com/rossbrigoli/skquad/gitops-service/internal/httpapi"
	"github.com/rossbrigoli/skquad/gitops-service/internal/promote"
)

func main() {
	configPath := flag.String("config", "/etc/gitops-service/config.yaml", "path to service config YAML")
	flag.Parse()

	if err := run(*configPath); err != nil {
		log.Fatalf("gitops-service: %v", err)
	}
}

func run(configPath string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	store, err := authn.LoadStore(cfg.PrincipalsFile)
	if err != nil {
		return err
	}
	tokRaw, err := os.ReadFile(cfg.GitHubTokenFile)
	if err != nil {
		return fmt.Errorf("read github token: %w", err)
	}
	token := strings.TrimSpace(string(tokRaw))
	if token == "" {
		return errors.New("github token file is empty")
	}

	log.Printf("gitops-service: repo=%s/%s base=%s components=%d",
		cfg.GitHubOwner, cfg.GitHubRepo, cfg.BaseBranch, len(cfg.Components))

	client := gh.New(cfg.APIBaseURL, token, cfg.GitHubOwner, cfg.GitHubRepo)
	val := promote.NewValidator(cfg.Components, cfg.Limits)
	orch := promote.NewOrchestrator(client, cfg, val)
	srv := httpapi.NewServer(httpapi.Deps{
		Store: store, Val: val, Orch: orch, Audit: audit.NewLogger(),
	})

	httpSrv := &http.Server{Addr: cfg.Listen, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		log.Printf("gitops-service: listening on %s", cfg.Listen)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutdownCtx)
	}
}
