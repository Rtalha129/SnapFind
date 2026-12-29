package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func unixHTTPClient(socketPath string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socketPath)
			},
		},
		Timeout: 3 * time.Second,
	}
}

func TestDaemonRejectsNonLoopbackHTTPAddr(t *testing.T) {
	_, err := New(Config{
		RootDir:  t.TempDir(),
		HTTPAddr: "0.0.0.0:7777",
	})
	if !errors.Is(err, ErrNonLoopbackAddr) {
		t.Fatalf("expected ErrNonLoopbackAddr, got %v", err)
	}
}

func TestDaemonUnixSocketEndToEndAndPersistence(t *testing.T) {
	root := t.TempDir()
	stateDir := t.TempDir()
	// Use /tmp for the Unix socket because macOS limits sockaddr_un.sun_path to 104 bytes
	// and t.TempDir() with long test names exceeds that limit.
	sockDir, err := os.MkdirTemp("/tmp", "sf-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "s.sock")
	indexPath := filepath.Join(stateDir, "index.bin")
	histPath := filepath.Join(stateDir, ".zsh_history")

	if err := os.WriteFile(filepath.Join(root, "architecture.md"),
		[]byte("SnapFind uses pure Go HNSW and BM25 hybrid search on macOS."), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(histPath,
		[]byte(": 1700000001:0;go test -race ./...\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	d, err := New(Config{
		RootDir:       root,
		IndexPath:     indexPath,
		SocketPath:    sockPath,
		HistoryFiles:  []string{histPath},
		WatchInterval: 25 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New daemon failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- d.Serve(ctx)
	}()

	// Wait for socket to appear or Serve to fail fast.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case serveErr := <-errCh:
			cancel()
			t.Fatalf("daemon Serve failed before socket ready: %v", serveErr)
		default:
		}
		if _, err := os.Stat(sockPath); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	info, err := os.Stat(sockPath)
	if err != nil {
		cancel()
		t.Fatalf("socket not created: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("expected socket permissions 0600, got %o", info.Mode().Perm())
	}

	client := unixHTTPClient(sockPath)

	// 1. Health check.
	resp, err := client.Get("http://unix/v1/health")
	if err != nil {
		cancel()
		t.Fatalf("GET /v1/health failed: %v", err)
	}
	var health HealthResponse
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		_ = resp.Body.Close()
		cancel()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if health.Status != "ok" || health.Documents != 2 || health.Chunks != 2 {
		t.Fatalf("unexpected health: %+v", health)
	}

	// 2. Hybrid search matches architecture.md.
	resp, err = client.Get("http://unix/v1/search?q=HNSW+hybrid+macOS&mode=hybrid&k=3")
	if err != nil {
		cancel()
		t.Fatalf("GET /v1/search failed: %v", err)
	}
	var sResp SearchResponse
	if err := json.NewDecoder(resp.Body).Decode(&sResp); err != nil {
		_ = resp.Body.Close()
		cancel()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(sResp.Hits) == 0 || filepath.Base(sResp.Hits[0].FilePath) != "architecture.md" {
		t.Fatalf("expected architecture.md first, got %+v", sResp)
	}

	// 3. Explicit shell history search works.
	resp, err = client.Get("http://unix/v1/search?q=go+test+race&mode=hybrid&k=2")
	if err != nil {
		cancel()
		t.Fatalf("history search failed: %v", err)
	}
	if err := json.NewDecoder(resp.Body).Decode(&sResp); err != nil {
		_ = resp.Body.Close()
		cancel()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if len(sResp.Hits) == 0 || sResp.Hits[0].FilePath != histPath {
		t.Fatalf("expected zsh history hit, got %+v", sResp)
	}

	// 4. Add a new file and verify incremental POST /v1/reindex picks it up.
	if err := os.WriteFile(filepath.Join(root, "cooking.txt"),
		[]byte("Sourdough starter hydration and Dutch oven baking."), 0o644); err != nil {
		cancel()
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, "http://unix/v1/reindex", nil)
	resp, err = client.Do(req)
	if err != nil {
		cancel()
		t.Fatalf("POST /v1/reindex failed: %v", err)
	}
	var rStats ReindexStats
	if err := json.NewDecoder(resp.Body).Decode(&rStats); err != nil {
		_ = resp.Body.Close()
		cancel()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if rStats.Added != 1 {
		t.Errorf("expected Added=1 after new file, got %+v", rStats)
	}

	// 5. Graceful shutdown removes socket and preserves binary snapshot.
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("Serve returned error on shutdown: %v", err)
	}
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Errorf("expected socket removed on shutdown, got err=%v", err)
	}
	if _, err := os.Stat(indexPath); err != nil {
		t.Errorf("expected binary snapshot persisted at %s: %v", indexPath, err)
	}

	// 6. Restarting daemon hydrates snapshot cleanly with all 3 docs.
	d2, err := New(Config{
		RootDir:      root,
		IndexPath:    indexPath,
		SocketPath:   sockPath,
		HistoryFiles: []string{histPath},
	})
	if err != nil {
		t.Fatalf("restart daemon failed: %v", err)
	}
	if d2.store.Len() != 3 {
		t.Errorf("expected 3 hydrated chunks from snapshot, got %d", d2.store.Len())
	}
}
