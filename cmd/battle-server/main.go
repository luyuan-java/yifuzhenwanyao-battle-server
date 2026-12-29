package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/httpapi"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/sim"
)

func main() {
	addr := envOr("YIFU_BATTLE_ADDR", ":18082")
	sharedSecret := envOr("YIFU_BATTLE_SHARED_SECRET", "yifu-dev-shared-secret-change-in-prod")
	corsOrigin := envOr("YIFU_CORS_ORIGIN", "*")

	manager := sim.NewRoomManager(sharedSecret)
	api := httpapi.NewServer(manager, sharedSecret, corsOrigin)

	srv := &http.Server{
		Addr:              addr,
		Handler:           api.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("yifuzhenwanyao-battle-server listening on %s", addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("battle server failed: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	log.Printf("shutting down battle server")
	manager.ShutdownAll()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
