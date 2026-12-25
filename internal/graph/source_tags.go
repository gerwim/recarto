package graph

import (
	"bytes"
	"context"
	"hash/fnv"
	"strconv"
	"strings"

	"github.com/gerwim/recarto/internal/terms"
)

// The index stores only document membership. A fingerprint is a candidate
// filter. Neither a hash match nor the presence of all the words establishes
// a source location. Verify the current bytes before using a match.
const (
	phraseBit        = uint32(1 << 31)
	unfilteredSource = "unfiltered"
)

func sourceFingerprint(s string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(s))
	return h.Sum32()
}

func wordFingerprint(word string) uint32 {
	root := strings.TrimSuffix(inflectionRoot(word), "e")
	return sourceFingerprint(root) &^ phraseBit
}

// Sample only spaces between words. Allow one adjacent punctuation byte
// (as in "error: %s") and keep UTF-8 bytes intact. Skipping operator and
// padding runs avoids indexing most code formatting. Every window in a
// query is also present in any line containing it, even mid-identifier.
// Phrases without usable windows take the bounded literal scan instead.
func phraseFingerprints(src []byte, add func(uint32)) {
	for i := 3; i+3 < len(src); i++ {
		if src[i] == ' ' && wordSide(src[i-1], src[i-2]) && wordSide(src[i+1], src[i+2]) {
			add(sourceFingerprint(string(src[i-3:i+4])) | phraseBit)
		}
	}
}

func wordSide(edge, next byte) bool {
	word := func(b byte) bool {
		return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b >= 0x80
	}
	return edge > ' ' && (word(edge) || word(next))
}

func sourceTags(path string, src []byte) string {
	if len(src) > maxEvidenceFile || bytes.IndexByte(src, 0) >= 0 {
		return unfilteredSource
	}
	seen := make(map[uint32]struct{})
	tags := make([]byte, 0, min(len(src), 16<<10))
	add := func(h uint32) {
		if _, ok := seen[h]; ok {
			return
		}
		seen[h] = struct{}{}
		tags = strconv.AppendUint(tags, uint64(h), 36)
		tags = append(tags, ' ')
	}
	phraseFingerprints(src, add)
	// Only production code is eligible for implementation expansion.
	// Tests and fixtures remain searchable for exact literals above.
	if !isTestPath(path) && !isFixturePath(path) {
		for _, raw := range []string{path, string(src)} {
			for _, w := range terms.IndexWords(raw) {
				if len(w) < 2 || len(w) > 64 {
					continue
				}
				word := strings.ToLower(terms.SingularAcronym(w))
				if !graphFiller(word) {
					add(wordFingerprint(word))
				}
			}
		}
	}
	return string(tags)
}

func (s *writeStmts) writeSource(ctx context.Context, tags string) (int64, error) {
	res, err := s.source.ExecContext(ctx, tags)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}
