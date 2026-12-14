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

func addEmbeddingFeature(vec *[EmbeddingDim]float32, key string, weight float32) {
	h := fnv1a64(key)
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
	analyzed := e.AnalyzeText(trimmed, DefaultAnalyzeOptions())
	syn := e.Synonyms()
	for _, term := range analyzed.Terms {
		addEmbeddingFeature(&vec, term, 1.0)
		if canon, ok := syn.Canonical(term); ok {
			addEmbeddingFeature(&vec, "syn:"+canon, 1.3)
		}
	}
	for _, gram := range analyzed.CharNgrams {
		if utf8.RuneCountInString(gram) >= 3 {
			addEmbeddingFeature(&vec, "g:"+gram, 0.35)
		}
	}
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
