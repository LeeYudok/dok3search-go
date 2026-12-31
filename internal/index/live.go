package index

import (
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// ScopeLookup returns the indexed ACL without reading a document body.
type ScopeLookup func(string) (domain.AclScope, bool)

// Changes shadows stale IDs even when the replacement no longer matches.
type Changes struct {
	Sources map[string]bool
	States  map[string]string
	Matches []StoredDoc
	Status  string
}

// A missing path in a scanned folder is deleted even if scan_state was lost.
func (c *Changes) state(d *StoredDoc) string {
	if state := c.States[d.ID]; state != "" {
		return state
	}
	if c.Sources[d.SourceID] && d.HasSamplePath && d.ID == d.SourceID+":"+d.SamplePath {
		return "deleted"
	}
	return "current"
}

// SearchWithChanges pins one snapshot for permission checks and ranking.
func (idx *Index) SearchWithChanges(p domain.Principal, r domain.SearchRequest, load func(domain.Principal, domain.SearchRequest, ScopeLookup) Changes) domain.SearchResponse {
	s := idx.acquire()
	defer s.release()
	r = r.Normalized()
	p.AllowedScopes = p.EffectiveScopes(r.RequestedScope)
	delta := load(p, r, func(id string) (domain.AclScope, bool) {
		i, ok := s.DocByID[id]
		if !ok {
			return domain.AclScope{}, false
		}
		return s.Docs[i].AclScope, true
	})
	// Never label an incomplete scan as current. Unsupported formats are
	// individually shadowed and do not invalidate the remaining matches.
	if delta.Status != "ok" && delta.Status != "unsupported_format" {
		p.AllowedScopes = nil
		delta.Matches = nil
	}
	resp := s.search(idx.engine, p, r, extras{delta: &delta})
	resp.LiveStatus = delta.Status
	for i := range resp.Hits {
		hit := &resp.Hits[i]
		hit.Origin, hit.State = "index", "current"
		if state := delta.States[hit.DocumentID]; state == "modified" || state == "new" {
			hit.Origin, hit.State = "live", state
		}
	}
	return resp
}
