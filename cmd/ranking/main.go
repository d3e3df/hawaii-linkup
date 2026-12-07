package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"

	rankingv1 "hawaii-linkup/api/ranking/v1"
	"hawaii-linkup/internal/ranking"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("ranking stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	address := os.Getenv("RANKING_LISTEN_ADDR")
	if address == "" {
		address = "127.0.0.1:9090"
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", address)
	if err != nil {
		return fmt.Errorf("listen for ranking: %w", err)
	}

	server := grpc.NewServer(grpc.MaxRecvMsgSize(ranking.MaxWireBytes), grpc.MaxSendMsgSize(ranking.MaxWireBytes))
	rankingv1.RegisterRankingServer(server, ranking.Server{})
	result := make(chan error, 1)
	go func() { result <- server.Serve(listener) }()
	slog.Info("ranking listening", "address", listener.Addr())

	select {
	case err := <-result:
		return err
	case <-ctx.Done():
	}
	timer := time.AfterFunc(2*time.Second, server.Stop)
	defer timer.Stop()
	server.GracefulStop()
	return <-result
}
