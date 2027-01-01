package index

import (
	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// EmbeddingChunk names what is embedded for a document. Change it together
// with EmbeddingText so vectors of the old policy are never reused.
const EmbeddingChunk = "title-summary-snippet1200-v1"

// EmbeddingText returns the text that stands for d in vector search. The hash
// embedding and a model embedding use the same text.
func (d *StoredDoc) EmbeddingText() string {
	return d.Title + " " + d.Summary + " " + d.SnippetSource
}

// Similarity scores a document; false means it has no vector yet.
type Similarity func(*StoredDoc) (float64, bool)

// Vectors supplies the similarities of an embedding model.
type Vectors interface {
	// Query embeds text. A nil Similarity comes with the reason.
	Query(text string) (Similarity, string)
	// Changed is called after every snapshot swap and must not block.
	Changed()
}

// SetVectors replaces the hash embedding with v. Call it before serving.
func (idx *Index) SetVectors(v Vectors) { idx.vectors = v }

// EachDoc calls fn for every document of the active snapshot.
func (idx *Index) EachDoc(fn func(*StoredDoc)) {
	s := idx.acquire()
	defer s.release()
	s.eachDoc(fn)
}

// modelSearch runs a semantic or hybrid request with the model's similarities.
// Without them hybrid keeps the keyword scores only and semantic uses the hash
// embedding for every document, so one ranking never mixes two embeddings.
func (idx *Index) modelSearch(principal domain.Principal, norm domain.SearchRequest) (domain.SearchResponse, bool) {
	if idx.vectors == nil || norm.SearchMode != domain.ModeSemantic && norm.SearchMode != domain.ModeHybrid {
		return domain.SearchResponse{}, false
	}
	free := domain.ParseQueryOperators(norm.Query).FreeQuery
	if free == "" {
		return domain.SearchResponse{}, false
	}
	// The snapshot is pinned only after the network call.
	sim, reason := idx.vectors.Query(free)
	used := &domain.EmbeddingUse{Used: "model"}
	x := extras{model: sim}
	if sim == nil {
		used.Used, used.Reason = "hash", reason
		if norm.SearchMode == domain.ModeHybrid {
			used.Used, x.keywordOnly = "keyword", true
		}
	}
	snap := idx.acquire()
	defer snap.release()
	resp := snap.search(idx.engine, principal, norm, x)
	resp.Embedding = used
	return resp, true
}

// extras changes how one search gets its candidates.
type extras struct {
	delta       *Changes
	model       Similarity
	keywordOnly bool
}

// minModelShare is the part of the best similarity a document needs to be a
// vector result. Models differ in scale, so a fixed cutoff does not carry over.
const minModelShare = 0.6

// similarities scores the allowed documents that pass the filters. A document
// needs more than the returned minimum to be a result on similarity alone.
type similarities struct {
	at                func(uint32) float64
	semantic, keyless float64
}

func (s *Snapshot) similarities(eng *analyzer.Engine, query string, allowed []bool, filters domain.SearchFilters, x extras) similarities {
	if x.keywordOnly {
		return similarities{at: func(uint32) float64 { return 0 }}
	}
	if x.model == nil {
		qVec := eng.EmbedText(query)
		return similarities{func(id uint32) float64 { return float64(s.cosineEmbed(id, &qVec)) }, 0.08, minHybridSim}
	}
	sims := make([]float64, s.total)
	best := 0.0
	for i := range s.total {
		if allowed != nil && !allowed[i] {
			continue
		}
		doc := s.doc(uint32(i))
		if !matchesBaseFilters(doc, filters) {
			continue
		}
		if v, ok := x.model(doc); ok {
			sims[i] = v
			best = max(best, v)
		}
	}
	return similarities{func(id uint32) float64 { return sims[id] }, best * minModelShare, best * minModelShare}
}
