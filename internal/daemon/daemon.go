package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rtalha129/SnapFind/internal/chunker"
	"github.com/Rtalha129/SnapFind/internal/crawler"
	"github.com/Rtalha129/SnapFind/internal/embedder"
	"github.com/Rtalha129/SnapFind/internal/search"
	"github.com/Rtalha129/SnapFind/internal/store"
)

// DefaultWatchInterval is the default daemon incremental watch cadence.
const DefaultWatchInterval = 5 * time.Second

// ErrNonLoopbackAddr is returned if HTTPAddr attempts to bind outside loopback (127.0.0.1 / ::1).
var ErrNonLoopbackAddr = errors.New("daemon: HTTP address must bind exclusively to a loopback IP")

// Config configures the local SnapFind indexing daemon and IPC transport.
type Config struct {
	RootDir       string   // single-root shorthand (used if RootDirs is empty)
	RootDirs      []string // optional multiple root directories to index/watch
	IndexPath     string
	SocketPath    string
	HTTPAddr      string // optional loopback-only fallback (e.g. 127.0.0.1:7777)
	AllowPDF      bool   // enables .pdf and .docx document extraction
	HistoryFiles  []string
	WatchInterval time.Duration
	ChunkConfig   chunker.Config
	EmbedDim      int
	MaxFileSize   int64
}

type fileState struct {
	modTime     time.Time
	size        int64
	contentHash string
	chunkIDs    []uint64
}

// ReindexStats summarizes changes applied during an indexing or reconciliation pass.
type ReindexStats struct {
	Added   int `json:"added"`
	Updated int `json:"updated"`
	Removed int `json:"removed"`
	Skipped int `json:"skipped"`
	Errors  int `json:"errors"`
}

// HealthResponse is returned by GET /v1/health.
type HealthResponse struct {
	Status    string   `json:"status"`
	Documents int      `json:"documents"`
	Chunks    int      `json:"chunks"`
	Roots     []string `json:"roots,omitempty"`
	Embedder  string   `json:"embedder"`
	UptimeMS  int64    `json:"uptime_ms"`
}

// SearchHitJSON is the wire format returned by GET /v1/search.
type SearchHitJSON struct {
	FilePath     string  `json:"file_path"`
	StartByte    int     `json:"start_byte"`
	EndByte      int     `json:"end_byte"`
	Score        float32 `json:"score"`
	VectorRank   int     `json:"vector_rank,omitempty"`
	LexicalRank  int     `json:"lexical_rank,omitempty"`
	VectorScore  float32 `json:"vector_score,omitempty"`
	LexicalScore float32 `json:"lexical_score,omitempty"`
	Snippet      string  `json:"snippet"`
}

// SearchResponse is returned by GET /v1/search.
type SearchResponse struct {
	Query     string          `json:"query"`
	Mode      string          `json:"mode"`
	ElapsedMS float64         `json:"elapsed_ms"`
	Hits      []SearchHitJSON `json:"hits"`
}

// Daemon orchestrates incremental crawling, chunking, embedding, persistence,
// and strictly local IPC serving for CLI and SwiftUI clients.
type Daemon struct {
	cfg       Config
	roots     []string
	crawlOpts crawler.Options
	emb       embedder.Embedder
	startedAt time.Time

	mu       sync.RWMutex
	store    *store.MemoryStore
	hnsw     *search.HNSW
	bm25     *search.BM25
	files    map[string]fileState
	watchers []*crawler.PollWatcher
	hisSet   map[string]struct{}
}

// New constructs a Daemon, loading any existing valid binary snapshot at cfg.IndexPath.
func New(cfg Config) (*Daemon, error) {
	roots := normalizeRoots(cfg.RootDir, cfg.RootDirs)
	if len(roots) == 0 {
		return nil, errors.New("daemon: RootDir or RootDirs is required")
	}
	if cfg.SocketPath == "" && cfg.HTTPAddr == "" {
		return nil, errors.New("daemon: either SocketPath or loopback HTTPAddr is required")
	}
	if cfg.HTTPAddr != "" {
		if err := validateLoopbackAddr(cfg.HTTPAddr); err != nil {
			return nil, err
		}
	}
	if cfg.EmbedDim <= 0 {
		cfg.EmbedDim = embedder.DefaultHashDim
	}
	if cfg.ChunkConfig.ChunkSize == 0 && cfg.ChunkConfig.Overlap == 0 {
		cfg.ChunkConfig = chunker.DefaultConfig()
	}
	if err := cfg.ChunkConfig.Validate(); err != nil {
		return nil, err
	}
	if cfg.WatchInterval <= 0 {
		cfg.WatchInterval = DefaultWatchInterval
	}
	if cfg.MaxFileSize <= 0 {
		cfg.MaxFileSize = crawler.DefaultMaxFileSize
	}

	crawlOpts := crawler.DefaultOptions()
	if cfg.AllowPDF {
		crawlOpts = crawler.DefaultOptionsWithDocs()
	}
	crawlOpts.MaxFileSize = cfg.MaxFileSize

	emb, err := embedder.NewHashEmbedder(cfg.EmbedDim)
	if err != nil {
		return nil, err
	}

	var st *store.MemoryStore
	if cfg.IndexPath != "" {
		if loaded, loadErr := store.LoadBinary(cfg.IndexPath); loadErr == nil && loaded.Dim() == emb.Dim() {
			st = loaded
		}
	}
	if st == nil {
		st, err = store.NewMemoryStore(emb.Dim())
		if err != nil {
			return nil, err
		}
	}

	hnsw, err := search.NewHNSW(search.DefaultHNSWConfig(emb.Dim()))
	if err != nil {
		return nil, err
	}
	bm25 := search.NewBM25(search.DefaultBM25Config())
	files := make(map[string]fileState)

	// Hydrate HNSW, BM25, and file-state map from any loaded snapshot records.
	if err := st.SearchView(func(records []store.ChunkRecord, vectors []float32, dim int) error {
		for i, rec := range records {
			if err := hnsw.Upsert(rec.ID, rec.Chunk, rec.Model, vectors[i*dim:(i+1)*dim]); err != nil {
				return err
			}
			bm25.Upsert(rec.ID, rec.Chunk, rec.Model)

			fs := files[rec.Chunk.FilePath]
			fs.modTime = rec.Chunk.ModTime
			fs.chunkIDs = append(fs.chunkIDs, rec.ID)
			files[rec.Chunk.FilePath] = fs
		}
		return nil
	}); err != nil {
		return nil, err
	}

	hisSet := make(map[string]struct{}, len(cfg.HistoryFiles))
	for _, hf := range cfg.HistoryFiles {
		clean := filepath.Clean(strings.TrimSpace(hf))
		if clean != "" && clean != "." {
			hisSet[clean] = struct{}{}
		}
	}

	watchers := make([]*crawler.PollWatcher, 0, len(roots))
	for _, root := range roots {
		watchers = append(watchers, crawler.NewPollWatcher(root, crawlOpts, cfg.WatchInterval))
	}

	return &Daemon{
		cfg:       cfg,
		roots:     roots,
		crawlOpts: crawlOpts,
		emb:       emb,
		startedAt: time.Now(),
		store:     st,
		hnsw:      hnsw,
		bm25:      bm25,
		files:     files,
		watchers:  watchers,
		hisSet:    hisSet,
	}, nil
}

// Reindex performs an incremental reconciliation pass over all configured roots and HistoryFiles,
// removing vanished files/directories and saving the binary snapshot when state changes.
func (d *Daemon) Reindex(ctx context.Context) (ReindexStats, error) {
	var entries []crawler.FileEntry
	for _, root := range d.roots {
		rootEntries, _, err := crawler.Crawl(ctx, root, d.crawlOpts)
		if err != nil {
			if len(d.roots) == 1 {
				return ReindexStats{}, err
			}
			continue
		}
		entries = append(entries, rootEntries...)
	}

	// Include explicitly opted-in shell history files (outside default hidden-file ignore rules).
	for hf := range d.hisSet {
		info, statErr := os.Stat(hf)
		if statErr != nil || info.IsDir() || info.Size() == 0 {
			continue
		}
		if d.cfg.MaxFileSize > 0 && info.Size() > d.cfg.MaxFileSize {
			continue
		}
		entries = append(entries, crawler.FileEntry{
			Path:    hf,
			Size:    info.Size(),
			ModTime: info.ModTime().UTC(),
		})
	}

	// Seed watcher snapshot in sync with this scan.
	seen := make(map[string]struct{}, len(entries))
	var stats ReindexStats

	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		seen[entry.Path] = struct{}{}
		op, err := d.indexEntry(ctx, entry)
		if err != nil {
			stats.Errors++
			continue
		}
		switch op {
		case crawler.OpCreate:
			stats.Added++
		case crawler.OpModify:
			stats.Updated++
		default:
			stats.Skipped++
		}
	}

	// Remove files (or entire deleted directories) that no longer exist.
	d.mu.Lock()
	var stale []string
	for path := range d.files {
		if _, ok := seen[path]; !ok {
			stale = append(stale, path)
		}
	}
	for _, path := range stale {
		d.removeFileLocked(path)
		stats.Removed++
	}
	d.mu.Unlock()

	if d.cfg.IndexPath != "" && (stats.Added > 0 || stats.Updated > 0 || stats.Removed > 0) {
		if err := d.store.SaveBinary(d.cfg.IndexPath); err != nil {
			return stats, err
		}
	}
	return stats, nil
}

func (d *Daemon) indexEntry(ctx context.Context, entry crawler.FileEntry) (crawler.EventOp, error) {
	d.mu.RLock()
	prev, exists := d.files[entry.Path]
	d.mu.RUnlock()

	if exists && prev.size == entry.Size && prev.modTime.Equal(entry.ModTime) {
		return 0, nil
	}

	data, err := os.ReadFile(entry.Path)
	if err != nil {
		return 0, err
	}

	sum := sha256.Sum256(data)
	fileHash := hex.EncodeToString(sum[:])

	// File timestamp changed (e.g. touch) without content changes: skip re-embedding.
	if exists && prev.contentHash == fileHash && prev.contentHash != "" {
		d.mu.Lock()
		st := d.files[entry.Path]
		st.modTime = entry.ModTime
		st.size = entry.Size
		d.files[entry.Path] = st
		d.mu.Unlock()
		return 0, nil
	}

	extracted, err := d.extractContent(entry.Path, data)
	if err != nil {
		return 0, err
	}
	if len(extracted) == 0 {
		if exists {
			d.mu.Lock()
			d.removeFileLocked(entry.Path)
			d.mu.Unlock()
		}
		return 0, nil
	}

	chunks, err := chunker.ChunkBytes(entry.Path, entry.ModTime, extracted, d.cfg.ChunkConfig)
	if err != nil {
		return 0, err
	}

	vecs := make([][]float32, len(chunks))
	for i, c := range chunks {
		vec, embErr := d.emb.Embed(ctx, c.Text)
		if embErr != nil {
			return 0, embErr
		}
		vecs[i] = vec
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	if exists {
		d.removeFileLocked(entry.Path)
	}

	ids := make([]uint64, 0, len(chunks))
	for i, c := range chunks {
		id, upErr := d.store.Upsert(c, vecs[i], d.emb.Name())
		if upErr != nil {
			return 0, upErr
		}
		if hErr := d.hnsw.Upsert(id, c, d.emb.Name(), vecs[i]); hErr != nil {
			return 0, hErr
		}
		d.bm25.Upsert(id, c, d.emb.Name())
		ids = append(ids, id)
	}

	d.files[entry.Path] = fileState{
		modTime:     entry.ModTime,
		size:        entry.Size,
		contentHash: fileHash,
		chunkIDs:    ids,
	}

	if exists {
		return crawler.OpModify, nil
	}
	return crawler.OpCreate, nil
}

func (d *Daemon) extractContent(path string, data []byte) ([]byte, error) {
	clean := filepath.Clean(path)
	if _, isHist := d.hisSet[clean]; isHist {
		return chunker.ExtractShellHistory(data), nil
	}
	switch strings.ToLower(filepath.Ext(clean)) {
	case ".pdf":
		return chunker.ExtractPDFText(data)
	case ".docx":
		return chunker.ExtractDOCXText(data)
	}
	if crawler.IsBinary(data) {
		return nil, nil
	}
	return data, nil
}

func (d *Daemon) removeFileLocked(path string) {
	st, ok := d.files[path]
	if ok {
		for _, id := range st.chunkIDs {
			d.hnsw.Delete(id)
			d.bm25.Delete(id)
		}
		delete(d.files, path)
	}
	d.store.DeleteByFile(path)
}

// Handler builds the local HTTP/JSON mux serving health, search, and reindex endpoints.
func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/health", d.handleHealth)
	mux.HandleFunc("/v1/search", d.handleSearch)
	mux.HandleFunc("/v1/reindex", d.handleReindex)
	return mux
}

func (d *Daemon) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	d.mu.RLock()
	docs := len(d.files)
	chunks := d.store.Len()
	d.mu.RUnlock()

	writeJSON(w, http.StatusOK, HealthResponse{
		Status:    "ok",
		Documents: docs,
		Chunks:    chunks,
		Roots:     d.roots,
		Embedder:  d.emb.Name(),
		UptimeMS:  time.Since(d.startedAt).Milliseconds(),
	})
}

func (d *Daemon) handleSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		http.Error(w, "missing query parameter 'q'", http.StatusBadRequest)
		return
	}
	topK := 10
	if kStr := r.URL.Query().Get("k"); kStr != "" {
		parsed, err := strconv.Atoi(kStr)
		if err != nil || parsed <= 0 {
			http.Error(w, "invalid query parameter 'k'", http.StatusBadRequest)
			return
		}
		if parsed > 100 {
			parsed = 100
		}
		topK = parsed
	}
	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
	if mode == "" {
		mode = "hybrid"
	}

	start := time.Now()
	d.mu.RLock()
	var (
		hits []SearchHitJSON
		err  error
	)
	switch mode {
	case "brute":
		var res []search.Result
		res, err = search.SearchText(r.Context(), d.emb, search.NewBruteForce(d.store), query, topK)
		hits = toSearchHits(res)
	case "hnsw":
		var res []search.Result
		res, err = search.SearchText(r.Context(), d.emb, d.hnsw, query, topK)
		hits = toSearchHits(res)
	case "hybrid":
		var res []search.HybridResult
		res, err = search.NewHybrid(d.emb, d.hnsw, d.bm25, search.DefaultHybridConfig()).Search(r.Context(), query, topK)
		hits = toHybridHits(res)
	default:
		d.mu.RUnlock()
		http.Error(w, "invalid mode (want brute, hnsw, or hybrid)", http.StatusBadRequest)
		return
	}
	d.mu.RUnlock()

	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, SearchResponse{
		Query:     query,
		Mode:      mode,
		ElapsedMS: float64(time.Since(start).Microseconds()) / 1000.0,
		Hits:      hits,
	})
}

func (d *Daemon) handleReindex(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	stats, err := d.Reindex(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

// Serve runs the initial index reconciliation, starts the incremental watcher loop,
// and serves local IPC requests until ctx is canceled.
func (d *Daemon) Serve(ctx context.Context) error {
	if _, err := d.Reindex(ctx); err != nil {
		return err
	}
	for _, w := range d.watchers {
		_, _, _ = w.ScanOnce(ctx)
	}

	ln, cleanupSocket, err := d.listen()
	if err != nil {
		return err
	}
	defer cleanupSocket()

	srv := &http.Server{
		Handler:           d.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	var wg sync.WaitGroup
	for _, w := range d.watchers {
		watchCh, err := w.Watch(ctx)
		if err != nil {
			_ = ln.Close()
			wg.Wait()
			return err
		}
		wg.Add(1)
		go func(ch <-chan []crawler.Event) {
			defer wg.Done()
			for batch := range ch {
				changed := false
				for _, ev := range batch {
					if ctx.Err() != nil {
						return
					}
					switch ev.Op {
					case crawler.OpCreate, crawler.OpModify:
						if op, err := d.indexEntry(ctx, ev.Entry); err == nil && op != 0 {
							changed = true
						}
					case crawler.OpRemove:
						d.mu.Lock()
						if _, exists := d.files[ev.Entry.Path]; exists {
							d.removeFileLocked(ev.Entry.Path)
							changed = true
						}
						d.mu.Unlock()
					}
				}
				if changed && d.cfg.IndexPath != "" {
					_ = d.store.SaveBinary(d.cfg.IndexPath)
				}
			}
		}(watchCh)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		wg.Wait()
		if d.cfg.IndexPath != "" {
			_ = d.store.SaveBinary(d.cfg.IndexPath)
		}
		return nil
	case serveErr := <-errCh:
		wg.Wait()
		if errors.Is(serveErr, http.ErrServerClosed) {
			return nil
		}
		return serveErr
	}
}

func (d *Daemon) listen() (net.Listener, func(), error) {
	if d.cfg.SocketPath != "" {
		sockPath := filepath.Clean(d.cfg.SocketPath)
		if err := os.MkdirAll(filepath.Dir(sockPath), 0o700); err != nil {
			return nil, func() {}, err
		}
		_ = os.Remove(sockPath)
		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			return nil, func() {}, err
		}
		if err := os.Chmod(sockPath, 0o600); err != nil {
			_ = ln.Close()
			_ = os.Remove(sockPath)
			return nil, func() {}, err
		}
		return ln, func() {
			_ = ln.Close()
			_ = os.Remove(sockPath)
		}, nil
	}

	if err := validateLoopbackAddr(d.cfg.HTTPAddr); err != nil {
		return nil, func() {}, err
	}
	ln, err := net.Listen("tcp", d.cfg.HTTPAddr)
	if err != nil {
		return nil, func() {}, err
	}
	return ln, func() { _ = ln.Close() }, nil
}

func validateLoopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNonLoopbackAddr, err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%w: %q", ErrNonLoopbackAddr, host)
	}
	return nil
}

func toSearchHits(results []search.Result) []SearchHitJSON {
	hits := make([]SearchHitJSON, len(results))
	for i, r := range results {
		hits[i] = SearchHitJSON{
			FilePath:  r.Chunk.FilePath,
			StartByte: r.Chunk.StartByte,
			EndByte:   r.Chunk.EndByte,
			Score:     r.Score,
			Snippet:   formatSnippet(r.Chunk.Text, 160),
		}
	}
	return hits
}

func toHybridHits(results []search.HybridResult) []SearchHitJSON {
	hits := make([]SearchHitJSON, len(results))
	for i, r := range results {
		hits[i] = SearchHitJSON{
			FilePath:     r.Chunk.FilePath,
			StartByte:    r.Chunk.StartByte,
			EndByte:      r.Chunk.EndByte,
			Score:        r.Score,
			VectorRank:   r.VectorRank,
			LexicalRank:  r.LexicalRank,
			VectorScore:  r.VectorScore,
			LexicalScore: r.LexicalScore,
			Snippet:      formatSnippet(r.Chunk.Text, 160),
		}
	}
	return hits
}

func formatSnippet(text string, maxRunes int) string {
	collapsed := strings.Join(strings.Fields(text), " ")
	runes := []rune(collapsed)
	if len(runes) <= maxRunes {
		return collapsed
	}
	return string(runes[:maxRunes]) + "..."
}

func normalizeRoots(single string, many []string) []string {
	var raw []string
	if len(many) > 0 {
		raw = many
	} else if strings.TrimSpace(single) != "" {
		raw = []string{single}
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, r := range raw {
		trimmed := strings.TrimSpace(r)
		if trimmed == "" {
			continue
		}
		clean := filepath.Clean(trimmed)
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
