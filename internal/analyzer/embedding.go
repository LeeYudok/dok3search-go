package analyzer

import (
	"math"
	"strings"
	"unicode/utf8"
)

// EmbeddingDim is the fixed dimensionality for deterministic FNV-1a hash embeddings.
const EmbeddingDim = 128

const (
	fnvOffsetBasis uint64 = 0xcbf29ce484222325
	fnvPrime       uint64 = 0x0100000001b3
)

func fnv1a64(s string) uint64 {
	h := fnvOffsetBasis
	for i := range len(s) {
		h ^= uint64(s[i])
		h *= fnvPrime
	}
	return h
}

func fnv1a64Continue(h uint64, s string) uint64 {
	for i := range len(s) {
		h ^= uint64(s[i])
		h *= fnvPrime
	}
	return h
}

func fnv1a64ContinueBytes(h uint64, b []byte) uint64 {
	for _, c := range b {
		h ^= uint64(c)
		h *= fnvPrime
	}
	return h
}

var (
	fnvSynPrefix  = fnv1a64("syn:")
	fnvGramPrefix = fnv1a64("g:")
)

func addEmbeddingFeature(vec *[EmbeddingDim]float32, key string, weight float32) {
	addEmbeddingHash(vec, fnv1a64(key), weight)
}

func addEmbeddingHash(vec *[EmbeddingDim]float32, h uint64, weight float32) {
	idx := int(h % EmbeddingDim)
	if (h>>63)&1 == 0 {
		vec[idx] += weight
	} else {
		vec[idx] -= weight
	}
}

// EmbedText computes an L2-normalized 128-dim deterministic feature-hashed embedding
// matching dok3-analyzer/src/embedding.rs.
func (e *Engine) EmbedText(text string) [EmbeddingDim]float32 {
	var vec [EmbeddingDim]float32
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return vec
	}
	syn := e.Synonyms()
	e.ForEachTerm(trimmed, true, func(term string) {
		addEmbeddingFeature(&vec, term, 1.0)
		if canon, ok := syn.Canonical(term); ok {
			addEmbeddingHash(&vec, fnv1a64Continue(fnvSynPrefix, canon), 1.3)
		}
	})
	ForEachCharNgram(trimmed, 0, func(gram []byte) {
		if utf8.RuneCount(gram) >= 3 {
			addEmbeddingHash(&vec, fnv1a64ContinueBytes(fnvGramPrefix, gram), 0.35)
		}
	})
	var sumSq float64
	for _, v := range vec {
		sumSq += float64(v) * float64(v)
	}
	norm := float32(math.Sqrt(sumSq))
	if norm > 0 {
		for i := range vec {
			vec[i] /= norm
		}
	}
	return vec
}

// CosineSimilarity computes dot product of two L2-normalized 128-dim embeddings.
func CosineSimilarity(a, b [EmbeddingDim]float32) float32 {
	var sum float32
	for i := range EmbeddingDim {
		sum += a[i] * b[i]
	}
	return sum
}
