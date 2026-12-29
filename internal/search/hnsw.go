package search

import (
	"context"
	"errors"
	"math"
	"math/rand"
	"sort"
	"sync"

	"github.com/Rtalha129/SnapFind/internal/chunker"
)

const (
	// DefaultHNSWM is the default maximum number of bidirectional links per node on layers > 0.
	DefaultHNSWM = 16
	// DefaultHNSWEfConstruction is the default candidate beam width during graph construction.
	DefaultHNSWEfConstruction = 100
	// DefaultHNSWEfSearch is the default candidate beam width during queries.
	DefaultHNSWEfSearch = 64
)

// ErrInvalidHNSWConfig is returned when HNSW configuration values are out of range.
var ErrInvalidHNSWConfig = errors.New("search: invalid HNSW config")

// HNSWConfig configures the Hierarchical Navigable Small World (HNSW) index.
type HNSWConfig struct {
	Dim            int
	M              int
	EfConstruction int
	EfSearch       int
	Seed           int64
}

// DefaultHNSWConfig returns balanced defaults for local desktop corpora.
func DefaultHNSWConfig(dim int) HNSWConfig {
	return HNSWConfig{
		Dim:            dim,
		M:              DefaultHNSWM,
		EfConstruction: DefaultHNSWEfConstruction,
		EfSearch:       DefaultHNSWEfSearch,
		Seed:           42,
	}
}

type hnswNode struct {
	id        uint64
	chunk     chunker.Chunk
	model     string
	level     int
	deleted   bool
	zero      bool
	neighbors [][]int
}

// HNSW is a pure-Go, concurrency-safe Hierarchical Navigable Small World index
// (Malkov & Yashunin, 2018) using cosine distance over L2-normalized vectors stored
// in a contiguous flat float32 slab.
type HNSW struct {
	mu          sync.RWMutex
	dim         int
	m           int
	mMax0       int
	efConstruct int
	efSearch    int
	mL          float64
	rng         *rand.Rand

	entryNode int
	maxLevel  int
	liveCount int

	nodes       []hnswNode
	vectors     []float32 // flat row-major L2-normalized slab: len == len(nodes)*dim
	idToNode    map[uint64]int
	visitedPool sync.Pool
}

// NewHNSW constructs an empty HNSW index validated against cfg.
func NewHNSW(cfg HNSWConfig) (*HNSW, error) {
	if cfg.Dim <= 0 {
		return nil, ErrInvalidHNSWConfig
	}
	if cfg.M == 0 {
		cfg.M = DefaultHNSWM
	}
	if cfg.M < 2 {
		return nil, ErrInvalidHNSWConfig
	}
	if cfg.EfConstruction <= 0 {
		cfg.EfConstruction = DefaultHNSWEfConstruction
	}
	if cfg.EfSearch <= 0 {
		cfg.EfSearch = DefaultHNSWEfSearch
	}

	h := &HNSW{
		dim:         cfg.Dim,
		m:           cfg.M,
		mMax0:       cfg.M * 2,
		efConstruct: cfg.EfConstruction,
		efSearch:    cfg.EfSearch,
		mL:          1.0 / math.Log(float64(cfg.M)),
		rng:         rand.New(rand.NewSource(cfg.Seed)),
		entryNode:   -1,
		maxLevel:    -1,
		idToNode:    make(map[uint64]int),
	}
	h.visitedPool.New = func() any {
		return &visitedSet{}
	}
	return h, nil
}

// Dim returns the fixed embedding dimensionality.
func (h *HNSW) Dim() int {
	return h.dim
}

// Len returns the number of live (non-deleted) records in the index.
func (h *HNSW) Len() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.liveCount
}

// SetEfSearch updates the query-time candidate beam width (values <= 0 are ignored).
func (h *HNSW) SetEfSearch(ef int) {
	if ef <= 0 {
		return
	}
	h.mu.Lock()
	h.efSearch = ef
	h.mu.Unlock()
}

// Upsert inserts or replaces the record identified by id using cosine distance.
// Replacing an existing ID tombstones the prior node to preserve graph connectivity.
func (h *HNSW) Upsert(id uint64, chunk chunker.Chunk, model string, vec []float32) error {
	if len(vec) != h.dim {
		return ErrDimensionMismatch
	}

	normVec := make([]float32, h.dim)
	copy(normVec, vec)
	isZero := normalizeFloat32(normVec)

	h.mu.Lock()
	defer h.mu.Unlock()

	if oldIdx, exists := h.idToNode[id]; exists && !h.nodes[oldIdx].deleted {
		h.nodes[oldIdx].deleted = true
		h.liveCount--
	}

	level := h.sampleLevel()
	nodeIdx := len(h.nodes)

	h.nodes = append(h.nodes, hnswNode{
		id:        id,
		chunk:     chunk,
		model:     model,
		level:     level,
		zero:      isZero,
		neighbors: make([][]int, level+1),
	})
	h.vectors = append(h.vectors, normVec...)
	h.idToNode[id] = nodeIdx
	h.liveCount++

	if h.entryNode == -1 {
		h.entryNode = nodeIdx
		h.maxLevel = level
		return nil
	}

	cur := h.entryNode
	curDist := h.distToVec(cur, normVec, isZero)

	// Phase 1: greedy descent from top layer down to level+1.
	for l := h.maxLevel; l > level; l-- {
		cur, curDist = h.greedyClosest(cur, curDist, normVec, isZero, l)
	}

	// Phase 2: beam search and bidirectional heuristic linking from min(level, maxLevel) down to 0.
	topConnect := level
	if h.maxLevel < topConnect {
		topConnect = h.maxLevel
	}

	vs := h.visitedPool.Get().(*visitedSet)
	defer h.visitedPool.Put(vs)

	for l := topConnect; l >= 0; l-- {
		candidates := h.searchLayer(normVec, isZero, cur, h.efConstruct, l, false, vs)
		maxM := h.m
		if l == 0 {
			maxM = h.mMax0
		}

		// Filter out self just in case and select diverse neighbors (Algorithm 4).
		filtered := candidates[:0]
		for _, c := range candidates {
			if c.node != nodeIdx {
				filtered = append(filtered, c)
			}
		}
		selected := h.selectNeighborsHeuristic(filtered, maxM, true)
		h.nodes[nodeIdx].neighbors[l] = selected

		for _, nb := range selected {
			nbList := append(h.nodes[nb].neighbors[l], nodeIdx)
			if len(nbList) > maxM {
				nbVec := h.vectors[nb*h.dim : (nb+1)*h.dim]
				nbZero := h.nodes[nb].zero
				nbCands := make([]distNode, len(nbList))
				for i, other := range nbList {
					nbCands[i] = distNode{
						node: other,
						dist: h.distToVec(other, nbVec, nbZero),
					}
				}
				nbList = h.selectNeighborsHeuristic(nbCands, maxM, true)
			}
			h.nodes[nb].neighbors[l] = nbList
		}

		if len(filtered) > 0 {
			cur = filtered[0].node
		}
	}

	if level > h.maxLevel {
		h.entryNode = nodeIdx
		h.maxLevel = level
	}

	return nil
}

// Delete tombstones the node identified by id. Tombstoned nodes are never returned by Search
// but remain as routing bridges to keep graph connectivity intact.
func (h *HNSW) Delete(id uint64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	idx, ok := h.idToNode[id]
	if !ok {
		return false
	}
	if !h.nodes[idx].deleted {
		h.nodes[idx].deleted = true
		h.liveCount--
	}
	delete(h.idToNode, id)
	return true
}

// Search implements Searcher, returning up to topK approximate nearest neighbors ordered by
// descending cosine similarity (ties broken deterministically by ascending ID).
func (h *HNSW) Search(ctx context.Context, queryVec []float32, topK int) ([]Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if topK <= 0 {
		return nil, nil
	}
	if len(queryVec) != h.dim {
		return nil, ErrDimensionMismatch
	}

	qVec := make([]float32, h.dim)
	copy(qVec, queryVec)
	qZero := normalizeFloat32(qVec)

	h.mu.RLock()
	defer h.mu.RUnlock()

	if h.entryNode == -1 || h.liveCount == 0 {
		return nil, nil
	}

	cur := h.entryNode
	curDist := h.distToVec(cur, qVec, qZero)
	for l := h.maxLevel; l > 0; l-- {
		cur, curDist = h.greedyClosest(cur, curDist, qVec, qZero, l)
	}

	ef := h.efSearch
	if topK > ef {
		ef = topK
	}

	vs := h.visitedPool.Get().(*visitedSet)
	defer h.visitedPool.Put(vs)

	found := h.searchLayer(qVec, qZero, cur, ef, 0, true, vs)
	if len(found) == 0 {
		return nil, nil
	}

	results := make([]Result, len(found))
	for i, item := range found {
		node := h.nodes[item.node]
		var score float32
		if !qZero && !node.zero {
			score = 1.0 - item.dist
			if score > 1 {
				score = 1
			} else if score < -1 {
				score = -1
			}
		}
		results[i] = Result{
			ID:    node.id,
			Chunk: node.chunk,
			Model: node.model,
			Score: score,
		}
	}

	sort.Slice(results, func(i, j int) bool {
		return isBetter(results[i].Score, results[i].ID, results[j].Score, results[j].ID)
	})

	if topK < len(results) {
		results = results[:topK]
	}
	return results, nil
}

func (h *HNSW) sampleLevel() int {
	u := 1.0 - h.rng.Float64()
	if u < 1e-12 {
		u = 1e-12
	}
	return int(math.Floor(-math.Log(u) * h.mL))
}

func (h *HNSW) greedyClosest(cur int, curDist float32, qVec []float32, qZero bool, layer int) (int, float32) {
	for {
		changed := false
		for _, nb := range h.nodes[cur].neighbors[layer] {
			d := h.distToVec(nb, qVec, qZero)
			if d < curDist {
				cur = nb
				curDist = d
				changed = true
			}
		}
		if !changed {
			return cur, curDist
		}
	}
}

func (h *HNSW) searchLayer(qVec []float32, qZero bool, entry int, ef int, layer int, skipDeleted bool, vs *visitedSet) []distNode {
	vs.reset(len(h.nodes))
	vs.visit(entry)

	entryDist := h.distToVec(entry, qVec, qZero)
	cands := make(minDistHeap, 0, ef)
	cands.push(distNode{node: entry, dist: entryDist})

	res := make(maxDistHeap, 0, ef)
	if !skipDeleted || !h.nodes[entry].deleted {
		res.push(distNode{node: entry, dist: entryDist})
	}

	for len(cands) > 0 {
		cur := cands.pop()
		if len(res) >= ef && cur.dist > res[0].dist {
			break
		}

		for _, nb := range h.nodes[cur.node].neighbors[layer] {
			if !vs.visit(nb) {
				continue
			}
			d := h.distToVec(nb, qVec, qZero)
			if len(res) < ef || d < res[0].dist {
				cands.push(distNode{node: nb, dist: d})
				if !skipDeleted || !h.nodes[nb].deleted {
					res.push(distNode{node: nb, dist: d})
					if len(res) > ef {
						res.pop()
					}
				}
			}
		}
	}

	out := make([]distNode, len(res))
	copy(out, res)
	sort.Slice(out, func(i, j int) bool {
		if out[i].dist != out[j].dist {
			return out[i].dist < out[j].dist
		}
		return out[i].node < out[j].node
	})
	return out
}

// selectNeighborsHeuristic implements Malkov & Yashunin Algorithm 4 (SELECT-NEIGHBORS-HEURISTIC)
// with keepPrunedConnections to maintain long-range edges across clusters.
func (h *HNSW) selectNeighborsHeuristic(candidates []distNode, maxM int, keepPruned bool) []int {
	if len(candidates) <= maxM {
		out := make([]int, len(candidates))
		for i, c := range candidates {
			out[i] = c.node
		}
		return out
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].dist != candidates[j].dist {
			return candidates[i].dist < candidates[j].dist
		}
		return candidates[i].node < candidates[j].node
	})

	selected := make([]distNode, 0, maxM)
	discarded := make([]distNode, 0, len(candidates))

	for _, e := range candidates {
		if len(selected) >= maxM {
			break
		}
		good := true
		eVec := h.vectors[e.node*h.dim : (e.node+1)*h.dim]
		eZero := h.nodes[e.node].zero
		for _, r := range selected {
			if h.distToVec(r.node, eVec, eZero) < e.dist {
				good = false
				break
			}
		}
		if good {
			selected = append(selected, e)
		} else {
			discarded = append(discarded, e)
		}
	}

	if keepPruned {
		for _, d := range discarded {
			if len(selected) >= maxM {
				break
			}
			selected = append(selected, d)
		}
	}

	out := make([]int, len(selected))
	for i, s := range selected {
		out[i] = s.node
	}
	return out
}

func (h *HNSW) distToVec(nodeIdx int, vec []float32, vecZero bool) float32 {
	if h.nodes[nodeIdx].zero || vecZero {
		return 1.0
	}
	a := h.vectors[nodeIdx*h.dim : (nodeIdx+1)*h.dim]
	d := 1.0 - dotFloat32(a, vec)
	if d < 0 {
		return 0
	}
	if d > 2 {
		return 2
	}
	return d
}

// dotFloat32 computes the inner product of two equal-length vectors with 4-way unrolling.
func dotFloat32(a, b []float32) float32 {
	n := len(a)
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+3 < n; i += 4 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
	}
	sum := s0 + s1 + s2 + s3
	for ; i < n; i++ {
		sum += a[i] * b[i]
	}
	return sum
}

// normalizeFloat32 normalizes v in place and reports whether v is a zero vector.
func normalizeFloat32(v []float32) bool {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return true
	}
	inv := float32(1.0 / math.Sqrt(sum))
	for i := range v {
		v[i] *= inv
	}
	return false
}

// visitedSet tracks visited node indices in O(1) without allocating a map per query.
type visitedSet struct {
	marks []uint32
	gen   uint32
}

func (v *visitedSet) reset(size int) {
	if len(v.marks) < size {
		newCap := size
		if newCap < len(v.marks)*2 {
			newCap = len(v.marks) * 2
		}
		v.marks = make([]uint32, newCap)
		v.gen = 1
		return
	}
	v.gen++
	if v.gen == 0 {
		for i := range v.marks {
			v.marks[i] = 0
		}
		v.gen = 1
	}
}

func (v *visitedSet) visit(idx int) bool {
	if v.marks[idx] == v.gen {
		return false
	}
	v.marks[idx] = v.gen
	return true
}

type distNode struct {
	node int
	dist float32
}

// minDistHeap is a typed zero-boxing binary min-heap popping the closest candidate first.
type minDistHeap []distNode

func (h *minDistHeap) push(x distNode) {
	s := append(*h, x)
	i := len(s) - 1
	for i > 0 {
		p := (i - 1) / 2
		if s[p].dist <= s[i].dist {
			break
		}
		s[p], s[i] = s[i], s[p]
		i = p
	}
	*h = s
}

func (h *minDistHeap) pop() distNode {
	s := *h
	top := s[0]
	n := len(s) - 1
	s[0] = s[n]
	s = s[:n]
	i := 0
	for {
		left := 2*i + 1
		if left >= n {
			break
		}
		smallest := left
		if right := left + 1; right < n && s[right].dist < s[left].dist {
			smallest = right
		}
		if s[i].dist <= s[smallest].dist {
			break
		}
		s[i], s[smallest] = s[smallest], s[i]
		i = smallest
	}
	*h = s
	return top
}

// maxDistHeap is a typed zero-boxing binary max-heap keeping the farthest result at index 0.
type maxDistHeap []distNode

func (h *maxDistHeap) push(x distNode) {
	s := append(*h, x)
	i := len(s) - 1
	for i > 0 {
		p := (i - 1) / 2
		if s[p].dist >= s[i].dist {
			break
		}
		s[p], s[i] = s[i], s[p]
		i = p
	}
	*h = s
}

func (h *maxDistHeap) pop() distNode {
	s := *h
	top := s[0]
	n := len(s) - 1
	s[0] = s[n]
	s = s[:n]
	i := 0
	for {
		left := 2*i + 1
		if left >= n {
			break
		}
		largest := left
		if right := left + 1; right < n && s[right].dist > s[left].dist {
			largest = right
		}
		if s[i].dist >= s[largest].dist {
			break
		}
		s[i], s[largest] = s[largest], s[i]
		i = largest
	}
	*h = s
	return top
}
