package memory

import (
	"context"
	"fmt"
	"math"
	"sort"

	"github.com/gerwim/recarto/internal/ledger"
)

// DefaultClusterMinSim is the default cosine similarity threshold for
// semantic cluster discovery.
const DefaultClusterMinSim = 0.78

// ClusterOptions configures read-only merge-candidate cluster discovery.
type ClusterOptions struct {
	MinSim float64 // required in (0, 1]
}

// ClusterMember summarizes an active memory belonging to a merge cluster.
type ClusterMember struct {
	ID                 string
	Kind               Kind
	Title              string
	Branch             string
	Pinned             bool
	Tokens             int
	UpvoteCount        int
	DownvoteCount      int
	NoiseCount         int
	ActiveDisputeCount int
	Refs               []Ref
}

// MemoryCluster is a connected component of >= 2 active memories of the same
// kind and branch/scope that share a code anchor or high semantic similarity.
type MemoryCluster struct {
	Kind             Kind
	Branch           string // "" for repo-global or workspace memories
	Scope            string // "repo" or "workspace"
	Members          []ClusterMember
	SharedRefs       []Ref   // distinct file/symbol refs shared by >= 2 members, sorted
	MaxSimilarity    float64 // highest pairwise cosine similarity among cluster members
	HasSimilarity    bool    // true when >= 2 members had valid embeddings
	TotalTokens      int     // sum of ledger.EstimateTokens(title + " " + body)
	EstimatedSavings int     // TotalTokens * (len(Members) - 1)
}

// ClusterReport is the output of Engine.DiscoverClusters.
type ClusterReport struct {
	Clusters        []MemoryCluster
	SemanticEnabled bool
}

type clusterPartKey struct {
	kind   Kind
	branch string
}

// DiscoverClusters finds merge-candidate clusters among active memories in e
// without mutating the store.
func (e *Engine) DiscoverClusters(ctx context.Context, opts ClusterOptions) (ClusterReport, error) {
	if math.IsNaN(opts.MinSim) || math.IsInf(opts.MinSim, 0) || opts.MinSim <= 0 || opts.MinSim > 1 {
		return ClusterReport{}, fmt.Errorf("min-sim must be in (0, 1] (got %v)", opts.MinSim)
	}
	semEnabled := e.emb != nil

	rows, err := e.st.DB.QueryContext(ctx,
		selectMemoriesSQL+` WHERE status = 'active' AND kind <> ? ORDER BY id ASC`,
		string(KindFeedback))
	if err != nil {
		return ClusterReport{}, err
	}
	recs, err := scanMemories(rows)
	rows.Close()
	if err != nil {
		return ClusterReport{}, err
	}
	if len(recs) < 2 {
		return ClusterReport{SemanticEnabled: semEnabled}, nil
	}
	if err := e.loadRefs(ctx, recs); err != nil {
		return ClusterReport{}, err
	}

	vecs, norms, err := e.loadClusterVectors(ctx, semEnabled)
	if err != nil {
		return ClusterReport{}, err
	}

	parts, partOrder := partitionClusterRecords(recs)
	var clusters []MemoryCluster
	for _, pk := range partOrder {
		group := parts[pk]
		if len(group) < 2 {
			continue
		}
		clusters = append(clusters, clusterPartition(pk, group, vecs, norms, opts.MinSim, semEnabled)...)
	}

	SortClusters(clusters)
	return ClusterReport{Clusters: clusters, SemanticEnabled: semEnabled}, nil
}

func (e *Engine) loadClusterVectors(ctx context.Context, semEnabled bool) (map[string][]float32, map[string]float64, error) {
	if !semEnabled {
		return nil, nil, nil
	}
	vecs, err := e.loadMemoryVectors(ctx, "", false)
	if err != nil {
		return nil, nil, err
	}
	norms := make(map[string]float64, len(vecs))
	for id, v := range vecs {
		if n := vectorNorm(v); n > 0 {
			norms[id] = n
		}
	}
	return vecs, norms, nil
}

func partitionClusterRecords(recs []*Record) (map[clusterPartKey][]*Record, []clusterPartKey) {
	parts := make(map[clusterPartKey][]*Record)
	var partOrder []clusterPartKey
	for _, r := range recs {
		k := clusterPartKey{kind: r.Kind, branch: r.Branch}
		if _, ok := parts[k]; !ok {
			partOrder = append(partOrder, k)
		}
		parts[k] = append(parts[k], r)
	}
	return parts, partOrder
}

func clusterPartition(pk clusterPartKey, group []*Record, vecs map[string][]float32, norms map[string]float64, minSim float64, semEnabled bool) []MemoryCluster {
	uf := newUnionFind(len(group))
	unionSharedRefs(uf, group)
	if semEnabled {
		unionSemanticPairs(uf, group, vecs, norms, minSim)
	}

	comps := make(map[int][]*Record)
	var compRoots []int
	for i, r := range group {
		root := uf.find(i)
		if _, ok := comps[root]; !ok {
			compRoots = append(compRoots, root)
		}
		comps[root] = append(comps[root], r)
	}
	var out []MemoryCluster
	for _, root := range compRoots {
		comp := comps[root]
		if len(comp) < 2 {
			continue
		}
		out = append(out, buildCluster(pk.kind, pk.branch, comp, vecs, norms, semEnabled))
	}
	return out
}

func unionSharedRefs(uf *unionFind, group []*Record) {
	type refKey struct {
		typ RefType
		val string
	}
	byRef := make(map[refKey][]int)
	for i, r := range group {
		seenRef := make(map[refKey]bool, len(r.Refs))
		for _, ref := range r.Refs {
			if ref.Type != RefFile && ref.Type != RefSymbol {
				continue
			}
			rk := refKey{typ: ref.Type, val: ref.Value}
			if seenRef[rk] {
				continue
			}
			seenRef[rk] = true
			byRef[rk] = append(byRef[rk], i)
		}
	}
	for _, idxs := range byRef {
		for k := 1; k < len(idxs); k++ {
			uf.union(idxs[0], idxs[k])
		}
	}
}

func unionSemanticPairs(uf *unionFind, group []*Record, vecs map[string][]float32, norms map[string]float64, minSim float64) {
	for i := 0; i < len(group); i++ {
		vi, ni := vecs[group[i].ID], norms[group[i].ID]
		if ni == 0 {
			continue
		}
		for j := i + 1; j < len(group); j++ {
			vj, nj := vecs[group[j].ID], norms[group[j].ID]
			if nj == 0 || len(vi) != len(vj) {
				continue
			}
			if cosineSimilarity(vi, ni, vj, nj) >= minSim {
				uf.union(i, j)
			}
		}
	}
}

func buildCluster(kind Kind, branch string, comp []*Record, vecs map[string][]float32, norms map[string]float64, semEnabled bool) MemoryCluster {
	sort.Slice(comp, func(i, j int) bool { return comp[i].ID < comp[j].ID })

	type refKey struct {
		typ RefType
		val string
	}
	refCounts := make(map[refKey]int)
	members := make([]ClusterMember, len(comp))
	totalTokens := 0
	for i, r := range comp {
		toks := ledger.EstimateTokens(r.Title + " " + r.Body)
		totalTokens += toks
		members[i] = ClusterMember{
			ID:                 r.ID,
			Kind:               r.Kind,
			Title:              r.Title,
			Branch:             r.Branch,
			Pinned:             r.Pinned,
			Tokens:             toks,
			UpvoteCount:        r.UpvoteCount,
			DownvoteCount:      r.DownvoteCount,
			NoiseCount:         r.NoiseCount,
			ActiveDisputeCount: r.ActiveDisputeCount,
			Refs:               r.Refs,
		}
		seenRef := make(map[refKey]bool, len(r.Refs))
		for _, ref := range r.Refs {
			if ref.Type != RefFile && ref.Type != RefSymbol {
				continue
			}
			rk := refKey{typ: ref.Type, val: ref.Value}
			if !seenRef[rk] {
				seenRef[rk] = true
				refCounts[rk]++
			}
		}
	}

	var sharedRefs []Ref
	for rk, cnt := range refCounts {
		if cnt >= 2 {
			sharedRefs = append(sharedRefs, Ref{Type: rk.typ, Value: rk.val})
		}
	}
	sort.Slice(sharedRefs, func(i, j int) bool {
		if sharedRefs[i].Type != sharedRefs[j].Type {
			return sharedRefs[i].Type < sharedRefs[j].Type
		}
		return sharedRefs[i].Value < sharedRefs[j].Value
	})

	maxSim := 0.0
	hasSim := false
	if semEnabled {
		for i := 0; i < len(comp); i++ {
			vi, ni := vecs[comp[i].ID], norms[comp[i].ID]
			if ni == 0 {
				continue
			}
			for j := i + 1; j < len(comp); j++ {
				vj, nj := vecs[comp[j].ID], norms[comp[j].ID]
				if nj == 0 || len(vi) != len(vj) {
					continue
				}
				cos := cosineSimilarity(vi, ni, vj, nj)
				if !hasSim || cos > maxSim {
					maxSim = cos
					hasSim = true
				}
			}
		}
	}

	return MemoryCluster{
		Kind:             kind,
		Branch:           branch,
		Scope:            "repo",
		Members:          members,
		SharedRefs:       sharedRefs,
		MaxSimilarity:    maxSim,
		HasSimilarity:    hasSim,
		TotalTokens:      totalTokens,
		EstimatedSavings: totalTokens * (len(members) - 1),
	}
}

// SortClusters orders clusters by estimated token savings descending, with
// deterministic tie-breakers.
func SortClusters(clusters []MemoryCluster) {
	sort.Slice(clusters, func(i, j int) bool {
		a, b := clusters[i], clusters[j]
		if a.EstimatedSavings != b.EstimatedSavings {
			return a.EstimatedSavings > b.EstimatedSavings
		}
		if len(a.Members) != len(b.Members) {
			return len(a.Members) > len(b.Members)
		}
		if a.MaxSimilarity != b.MaxSimilarity {
			return a.MaxSimilarity > b.MaxSimilarity
		}
		if a.Scope != b.Scope {
			return a.Scope < b.Scope
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Branch != b.Branch {
			return a.Branch < b.Branch
		}
		var aid, bid string
		if len(a.Members) > 0 {
			aid = a.Members[0].ID
		}
		if len(b.Members) > 0 {
			bid = b.Members[0].ID
		}
		return aid < bid
	})
}

type unionFind struct {
	parent []int
	rank   []int
}

func newUnionFind(n int) *unionFind {
	p := make([]int, n)
	for i := range p {
		p[i] = i
	}
	return &unionFind{parent: p, rank: make([]int, n)}
}

func (u *unionFind) find(x int) int {
	for u.parent[x] != x {
		u.parent[x] = u.parent[u.parent[x]]
		x = u.parent[x]
	}
	return x
}

func (u *unionFind) union(a, b int) {
	ra, rb := u.find(a), u.find(b)
	if ra == rb {
		return
	}
	if u.rank[ra] < u.rank[rb] {
		ra, rb = rb, ra
	}
	u.parent[rb] = ra
	if u.rank[ra] == u.rank[rb] {
		u.rank[ra]++
	}
}

func vectorNorm(v []float32) float64 {
	if len(v) == 0 {
		return 0
	}
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	return math.Sqrt(sum)
}

func cosineSimilarity(a []float32, normA float64, b []float32, normB float64) float64 {
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	cos := dot / (normA * normB)
	if cos > 1 {
		return 1
	}
	if cos < -1 {
		return -1
	}
	return cos
}
