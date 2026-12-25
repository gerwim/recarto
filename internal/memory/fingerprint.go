package memory

import (
	"hash/fnv"
	"math"

	"github.com/gerwim/recarto/internal/memtext"
)

const (
	// Word pairs: research-backed for short, identifier-heavy memory bodies.
	// 3-word shingles are too brittle here (a single reworded word on a ~10-word
	// body drops Jaccard to ~0.80, and heavy rewording falls BELOW topically-
	// related distinct facts — no threshold separates them). Bigrams keep enough
	// word-order signal to separate realistic re-statements (>=0.60) from distinct
	// same-kind facts (<=0.29). See dedupThreshold in engine.go.
	numHashes = 128
	// lshBands = 32 (rows = 4): the LSH S-curve knee ((1/b)^(1/r)) must sit at or
	// below dedupThreshold so true near-dups actually collide on a band at
	// candidate-generation time. 16x8 has a knee ~0.71 → only ~24% recall at
	// Jaccard 0.60; 32x4 has a knee ~0.42 → ~99% recall at 0.60.
	lshBands = 32
	lshRows  = numHashes / lshBands // rows per band (4)
)

// shingleSet returns the set of word-level k-shingles of text. Texts with fewer
// than two distinct tokens (tokenize deduplicates) fall back to the set
// of individual words.
func shingleSet(text string) map[string]struct{} {
	words := memtext.Tokenize(text)
	set := make(map[string]struct{}, len(words))
	if len(words) == 1 {
		set[words[0]] = struct{}{}
	}
	for i := 1; i < len(words); i++ {
		set[words[i-1]+" "+words[i]] = struct{}{}
	}
	return set
}

// Tokenize returns unique, whitespace-free words in order. Each adjacent
// pair therefore occurs at most once. Count matches directly to avoid
// constructing a second set for every MinHash candidate.
func shingleOverlap(set map[string]struct{}, words []string) float64 {
	count := len(words)
	matches := 0
	if count == 1 {
		if _, ok := set[words[0]]; ok {
			matches++
		}
	} else if count > 1 {
		count--
		for i := 1; i < len(words); i++ {
			if _, ok := set[words[i-1]+" "+words[i]]; ok {
				matches++
			}
		}
	}
	return jaccardRatio(len(set), count, matches)
}

// jaccard returns |a∩b| / |a∪b|. Two empty sets are defined as identical (1).
func jaccard(a, b map[string]struct{}) float64 {
	if len(a) > len(b) {
		a, b = b, a
	}
	inter := 0
	for k := range a {
		if _, ok := b[k]; ok {
			inter++
		}
	}
	return jaccardRatio(len(a), len(b), inter)
}

func jaccardRatio(a, b, inter int) float64 {
	union := a + b - inter
	if union == 0 {
		return 1
	}
	return float64(inter) / float64(union)
}

// hash64 hashes s with a per-permutation seed (FNV-1a over seed bytes + s).
func hash64(s string, seed uint64) uint64 {
	h := fnv.New64a()
	var sb [8]byte
	for i := 0; i < 8; i++ {
		sb[i] = byte(seed >> (8 * i))
	}
	_, _ = h.Write(sb[:])
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

// minHashSignature computes the numHashes-length MinHash signature of set.
func minHashSignature(set map[string]struct{}) [numHashes]uint64 {
	var sig [numHashes]uint64
	for i := range sig {
		sig[i] = math.MaxUint64
	}
	for sh := range set {
		for i := 0; i < numHashes; i++ {
			if h := hash64(sh, uint64(i)); h < sig[i] {
				sig[i] = h
			}
		}
	}
	return sig
}

// bandHashes condenses a signature into one hash per LSH band; two sets that
// agree on any band are near-duplicate candidates.
func bandHashes(sig [numHashes]uint64) [lshBands]uint64 {
	var bands [lshBands]uint64
	for b := 0; b < lshBands; b++ {
		h := fnv.New64a()
		var buf [8]byte
		for r := 0; r < lshRows; r++ {
			v := sig[b*lshRows+r]
			for i := 0; i < 8; i++ {
				buf[i] = byte(v >> (8 * i))
			}
			_, _ = h.Write(buf[:])
		}
		bands[b] = h.Sum64()
	}
	return bands
}

// simHash64 is a 64-bit SimHash fingerprint over the set's shingles. Stored on
// each memory for future compaction (Phase 3); dedup uses MinHash+Jaccard.
func simHash64(set map[string]struct{}) uint64 {
	var v [64]int
	for sh := range set {
		h := hash64(sh, 0)
		for i := 0; i < 64; i++ {
			if h&(1<<uint(i)) != 0 {
				v[i]++
			} else {
				v[i]--
			}
		}
	}
	var out uint64
	for i := 0; i < 64; i++ {
		if v[i] > 0 {
			out |= 1 << uint(i)
		}
	}
	return out
}
