//go:build integration && unix

package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"

	rankingv1 "hawaii-linkup/api/ranking/v1"
	"hawaii-linkup/fixtures"
	"hawaii-linkup/internal/ranking"
	"hawaii-linkup/internal/repository/postgres"
	"hawaii-linkup/migrations"
)

type blockedRanker struct {
	rankingv1.UnimplementedRankingServer
	started  chan struct{}
	release  chan struct{}
	canceled chan struct{}
	calls    atomic.Int32
}

func (r *blockedRanker) Rank(ctx context.Context, req *rankingv1.RankRequest) (*rankingv1.RankResponse, error) {
	if r.calls.Add(1) == 1 {
		close(r.started)
	}
	select {
	case <-ctx.Done():
		if r.calls.Load() == 1 {
			close(r.canceled)
		}
		return nil, status.FromContextError(ctx.Err()).Err()
	case <-r.release:
		return ranking.Server{}.Rank(ctx, req)
	}
}

func TestSignalWithActiveRankingRPC(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "linkup")
	buildCtx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	build := exec.CommandContext(buildCtx, "go", "build", "-o", binary, "./cmd/linkup")
	build.Dir = "../.."
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build backend: %v\n%s", err, output)
	}
	databaseURL := lifecycleDatabase(t)
	t.Run("graceful", func(t *testing.T) { exerciseSignal(t, binary, databaseURL, false) })
	t.Run("forced", func(t *testing.T) { exerciseSignal(t, binary, databaseURL, true) })
}

func exerciseSignal(t *testing.T, binary, databaseURL string, force bool) {
	t.Helper()
	ranker, rankAddr := startBlockedRanker(t)
	base, process, logs, exited := startSignalBackend(t, binary, databaseURL, rankAddr, force)
	waitFor(t, "ready API", func() bool {
		result := signalRequest(t.Context(), base+"/readyz")
		return result.err == nil && result.status == http.StatusOK
	})
	path := base + "/v1/me/recommendations?interest=mvp"
	first := requestAsync(t.Context(), path)
	awaitChannel(t, "RPC start", ranker.started)
	second := requestAsync(t.Context(), path)
	waitFor(t, "active=1 queued=1", func() bool {
		return strings.Contains(logs.String(), "active=1 queued=1")
	})
	requireReply(t, signalRequest(t.Context(), path), http.StatusServiceUnavailable, "overloaded")
	if err := process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "drain log", func() bool { return strings.Contains(logs.String(), "drain started") })
	requireReply(t, awaitChannel(t, "queued request", second), http.StatusServiceUnavailable, "draining")
	next := signalRequest(t.Context(), path)
	if next.err == nil {
		requireReply(t, next, http.StatusServiceUnavailable, "draining")
	}
	if calls := ranker.calls.Load(); calls != 1 {
		t.Fatalf("ranking received %d calls, want 1", calls)
	}

	checkSignalExit(t, force, ranker, first, exited, logs)
}

func checkSignalExit(t *testing.T, force bool, ranker *blockedRanker, first <-chan signalReply, exited <-chan error, logs *processLog) {
	t.Helper()
	if !force {
		close(ranker.release)
		requireReply(t, awaitChannel(t, "graceful HTTP", first), http.StatusOK, "remote")
		if err := awaitChannel(t, "graceful process exit", exited); err != nil {
			t.Fatalf("graceful exit: %v\n%s", err, logs.String())
		}
	} else {
		awaitChannel(t, "forced RPC cancellation", ranker.canceled)
		if result := awaitChannel(t, "forced HTTP", first); result.err == nil {
			t.Fatalf("expected the active connection to be closed: %+v", result)
		}
		err := awaitChannel(t, "forced process exit", exited)
		if err == nil || !strings.Contains(logs.String(), "grace period expired") {
			t.Fatalf("expected forced exit: %v\n%s", err, logs.String())
		}
	}
	assertCloseOrder(t, logs.String())
}

func assertCloseOrder(t *testing.T, logs string) {
	t.Helper()
	mon := strings.Index(logs, "database monitor stopped")
	handlers := strings.Index(logs, "active handlers finished")
	client := strings.Index(logs, "resource=ranking")
	pool := strings.Index(logs, "resource=postgres")
	if mon < 0 || handlers < 0 || client <= max(mon, handlers) || pool <= client {
		t.Fatalf("wrong shutdown order:\n%s", logs)
	}
	t.Logf("drain and resource closure observed:\n%s", logs)
}

func startBlockedRanker(t *testing.T) (*blockedRanker, string) {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &blockedRanker{started: make(chan struct{}), release: make(chan struct{}), canceled: make(chan struct{})}
	server := grpc.NewServer()
	rankingv1.RegisterRankingServer(server, r)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return r, listener.Addr().String()
}

type processLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *processLog) Write(data []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(data)
}

func (l *processLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func startSignalBackend(t *testing.T, binary, dsn, rankingAddress string, force bool) (string, *os.Process, *processLog, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, binary)
	grace := "8s"
	if force {
		grace = "3s"
	}
	cmd.Env = append(os.Environ(),
		"DATABASE_URL="+dsn, "LINKUP_ADDR=127.0.0.1:0", "LINKUP_LOG_LEVEL=debug",
		"LINKUP_RANKING_ADDR="+rankingAddress, "LINKUP_MAX_ACTIVE=1", "LINKUP_MAX_QUEUED=1",
		"LINKUP_RANKING_TIMEOUT=14s", "LINKUP_REQUEST_TIMEOUT=15s", "LINKUP_WRITE_TIMEOUT=17s",
		"LINKUP_SHUTDOWN_TIMEOUT="+grace,
	)
	logs := new(processLog)
	cmd.Stderr = logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	exitedDone := make(chan struct{})
	go func() {
		defer close(exitedDone)
		exited <- cmd.Wait()
	}()
	t.Cleanup(func() {
		cancel()
		awaitChannel(t, "backend process joined", exitedDone)
	})
	var address string
	waitFor(t, "backend listener", func() bool {
		_, after, ok := strings.Cut(logs.String(), "linkup listening\" address=")
		if ok {
			address, _, ok = strings.Cut(after, "\n")
		}
		return ok
	})
	return "http://" + strings.TrimSpace(address), cmd.Process, logs, exited
}

func lifecycleDatabase(t *testing.T) string {
	t.Helper()
	raw := os.Getenv("TEST_DATABASE_URL")
	if raw == "" {
		t.Fatal("TEST_DATABASE_URL is required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, raw)
	if err != nil {
		t.Fatalf("connect PostgreSQL: %v", err)
	}
	schema := fmt.Sprintf("lr56_signal_%d", time.Now().UnixNano())
	name := pgx.Identifier{schema}.Sanitize()
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if _, err := admin.Exec(cleanup, "DROP SCHEMA IF EXISTS "+name+" CASCADE"); err != nil {
			t.Errorf("drop lifecycle schema: %v", err)
		}
		if err := admin.Close(cleanup); err != nil {
			t.Errorf("close lifecycle DB: %v", err)
		}
	})
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+name); err != nil {
		t.Fatal(err)
	}
	dsn, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	query := dsn.Query()
	query.Set("search_path", schema)
	dsn.RawQuery = query.Encode()
	pool, err := postgres.NewPool(ctx, postgres.Config{DatabaseURL: dsn.String(), MaxConns: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := postgres.Migrate(ctx, pool, migrations.FS, fixtures.FS, true); err != nil {
		t.Fatal(err)
	}
	return dsn.String()
}

type signalReply struct {
	status int
	body   string
	err    error
}

func signalRequest(ctx context.Context, endpoint string) signalReply {
	ctx, cancel := context.WithTimeout(ctx, 19*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return signalReply{err: err}
	}
	req.Header.Set("X-Demo-User", "u10")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		return signalReply{err: err}
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	return signalReply{status: response.StatusCode, body: string(body), err: err}
}

func requestAsync(ctx context.Context, uri string) <-chan signalReply {
	reply := make(chan signalReply, 1)
	go func() { reply <- signalRequest(ctx, uri) }()
	return reply
}

func requireReply(t *testing.T, reply signalReply, code int, field string) {
	t.Helper()
	if reply.err != nil || reply.status != code || !strings.Contains(reply.body, field) {
		t.Fatalf("HTTP status %d, want %d containing %q: %+v", reply.status, code, field, reply)
	}
}

func awaitChannel[T any](t *testing.T, label string, result <-chan T) T {
	t.Helper()
	select {
	case value := <-result:
		return value
	case <-time.After(12 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
		var zero T
		return zero
	}
}

func waitFor(t *testing.T, label string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", label)
}
