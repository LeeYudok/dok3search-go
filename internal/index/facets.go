package index

import (
	"encoding/binary"
)

// facetGroups gives documents with the same category, topic, source and tags
// one number, so a search counts numbers and not strings.
type facetGroups struct {
	of    []uint32 // group by local document ID
	first []uint32 // a document of each group
}

func newFacetGroups(docs []StoredDoc) facetGroups {
	g := facetGroups{of: make([]uint32, len(docs))}
	byKey := make(map[string]uint32)
	var key []byte
	put := func(s string) {
		key = binary.AppendUvarint(key, uint64(len(s)))
		key = append(key, s...)
	}
	for i := range docs {
		d := &docs[i]
		key = key[:0]
		put(d.Category)
		put(d.facetTopic())
		put(d.Source)
		for _, t := range d.Tags {
			put(t)
		}
		n, ok := byKey[string(key)]
		if !ok {
			n = uint32(len(g.first))
			byKey[string(key)] = n
			g.first = append(g.first, uint32(i))
		}
		g.of[i] = n
	}
	return g
}

func (d *StoredDoc) facetTopic() string {
	if d.HasTopic {
		return d.Topic
	}
	return ""
}

// facetCounts holds the number of results by category, topic, tag and source.
type facetCounts struct {
	category, topic, tag, source map[string]int
}

func newFacetCounts() facetCounts {
	return facetCounts{make(map[string]int, 8), make(map[string]int, 8), make(map[string]int, 16), make(map[string]int, 4)}
}

// add counts n documents with the facets of d.
func (f facetCounts) add(d *StoredDoc, n int) {
	f.category[d.Category] += n
	if t := d.facetTopic(); t != "" {
		f.topic[t] += n
	}
	f.source[d.Source] += n
	for _, t := range d.Tags {
		if t != "" {
			f.tag[t] += n
		}
	}
}

// addIndexed counts the documents of docs that are in the snapshot. Higher
// numbers are live documents, which the caller counts.
func (s *Snapshot) addIndexed(f facetCounts, docs []scoredDoc) {
	counts := make([][]uint32, len(s.parts))
	at := 0
	for _, c := range docs {
		if int(c.docID) >= s.total {
			continue
		}
		// Neighbours are mostly in the same segment.
		for p := &s.parts[at]; c.docID < p.base || c.docID >= p.end(); p = &s.parts[at] {
			at = (at + 1) % len(s.parts)
		}
		p := &s.parts[at]
		if counts[at] == nil {
			counts[at] = make([]uint32, len(p.facets.first))
		}
		counts[at][p.facets.of[c.docID-p.base]]++
	}
	for i, groups := range counts {
		p := &s.parts[i]
		for g, n := range groups {
			if n > 0 {
				f.add(&p.docs[p.facets.first[g]], int(n))
			}
		}
	}
}
