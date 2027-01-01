package storage

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"runtime"
	"slices"
	"sync"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// metaChunk is how many documents are encoded at a time.
const metaChunk = 2048

// encodeMetaBytes returns persistedMeta as compressed JSON. docs is sorted by
// ID. The text is encoded and compressed in parts by several workers and never
// held as a whole: for many documents it is larger than all their metadata in
// memory. Every part is a gzip member of its own, which readers, those of
// earlier versions included, join again.
func encodeMetaBytes(seq uint64, docs []domain.Document, filenames map[string]string, classMap map[string]domain.DocumentClassification, packs []string) ([]byte, error) {
	names := make([]string, 0, len(filenames))
	for id := range filenames {
		names = append(names, id)
	}
	slices.Sort(names)

	// The other fields, with the documents and names left out.
	head, err := json.Marshal(struct {
		Sequence  uint64                                   `json:"sequence"`
		ClassMap  map[string]domain.DocumentClassification `json:"classifications,omitempty"`
		BodyPacks []string                                 `json:"body_packs,omitempty"`
	}{seq, classMap, packs})
	if err != nil {
		return nil, domain.WrapError(domain.ErrKindStorage, "marshal documents_meta.json.gz", err)
	}
	text := func(b []byte) func() ([]byte, error) { return func() ([]byte, error) { return b, nil } }
	parts := []func() ([]byte, error){text(append(head[:len(head)-1], `,"documents":[`...))}
	// list adds the elements of n values; part encodes some of them in brackets.
	list := func(n int, part func(from, to int) ([]byte, error)) {
		for from := 0; from < n; from += metaChunk {
			parts = append(parts, func() ([]byte, error) {
				raw, err := part(from, min(from+metaChunk, n))
				if err != nil {
					return nil, err
				}
				raw = raw[1 : len(raw)-1]
				if from > 0 {
					raw = append([]byte{','}, raw...)
				}
				return raw, nil
			})
		}
	}
	list(len(docs), func(from, to int) ([]byte, error) {
		some := make([]domain.Document, 0, to-from)
		for _, d := range docs[from:to] {
			some = append(some, stripHeavyFields(d))
		}
		return json.Marshal(some)
	})
	parts = append(parts, text([]byte(`],"filenames":{`)))
	list(len(names), func(from, to int) ([]byte, error) {
		some := make(map[string]string, to-from)
		for _, id := range names[from:to] {
			some[id] = filenames[id]
		}
		return json.Marshal(some)
	})
	parts = append(parts, text([]byte(`}}`)))

	members := make([][]byte, len(parts))
	errs := make([]error, len(parts))
	next := make(chan int, len(parts))
	for i := range parts {
		next <- i
	}
	close(next)
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(parts)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			gw, err := gzip.NewWriterLevel(nil, gzip.BestSpeed)
			for i := range next {
				if err != nil {
					errs[i] = err
					continue
				}
				raw, partErr := parts[i]()
				var out bytes.Buffer
				gw.Reset(&out)
				if partErr == nil {
					_, partErr = gw.Write(raw)
				}
				if partErr == nil {
					partErr = gw.Close()
				}
				members[i], errs[i] = out.Bytes(), partErr
			}
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, domain.WrapError(domain.ErrKindStorage, "encode documents_meta.json.gz", err)
		}
	}
	return slices.Concat(members...), nil
}
