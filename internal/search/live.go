package search

import (
	"github.com/LeeYudok/dok3search-go/internal/domain"
	"github.com/LeeYudok/dok3search-go/internal/index"
)

// LiveSearch checks local changes against the pinned index generation.
type LiveSearch interface {
	Changes(domain.Principal, domain.SearchRequest, index.ScopeLookup) index.Changes
}

// SetLiveSearch installs the optional adapter before serving requests.
func (s *Service) SetLiveSearch(live LiveSearch) { s.live = live }
func (s *Service) LiveEnabled() bool             { return s.live != nil }
