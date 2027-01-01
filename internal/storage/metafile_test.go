package storage

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// The metadata written in parts reads back, by the plain gzip and JSON readers
// that earlier versions use, as what one json.Marshal would have written.
func TestEncodeMetaBytesEqualsWholeDocument(t *testing.T) {
	for _, n := range []int{0, 1, metaChunk - 1, metaChunk, metaChunk + 1, 3*metaChunk + 5} {
		want := persistedMeta{
			Sequence:  7,
			Documents: []domain.Document{},
			Filenames: map[string]string{"gone,\"id\"": "a]}.md"},
			ClassMap:  map[string]domain.DocumentClassification{"d1": {Summary: "<요약>", Tags: []string{"x"}}},
			BodyPacks: []string{"documents_bodies-00000001.pack"},
		}
		docs := []domain.Document{}
		for i := range n {
			topic := "t"
			d := domain.Document{ID: fmt.Sprintf("d%06d", i), Title: "제목 \"<&>\"\n", Topic: &topic, Tags: []string{"a"}, AclScope: domain.PublicScope(), Body: "body"}
			docs = append(docs, d)
			want.Documents = append(want.Documents, stripHeavyFields(d))
			want.Filenames[d.ID] = fmt.Sprint(i, ".md")
		}
		raw, err := encodeMetaBytes(want.Sequence, docs, want.Filenames, want.ClassMap, want.BodyPacks)
		if err != nil {
			t.Fatal(err)
		}
		if n > 0 && docs[0].Body != "body" {
			t.Fatal("the documents were changed")
		}
		gr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(gr)
		if err != nil {
			t.Fatal(err)
		}
		whole, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		var got, exp persistedMeta
		if err := json.Unmarshal(text, &got); err != nil {
			t.Fatalf("%d documents: %v", n, err)
		}
		if err := json.Unmarshal(whole, &exp); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, exp) {
			t.Fatalf("%d documents: the metadata differs", n)
		}
		if len(text) > len(whole)+2 {
			t.Fatalf("%d documents: %d bytes of JSON, want %d", n, len(text), len(whole))
		}
	}
}

func TestEachDocumentMeta(t *testing.T) {
	s := NewInMemoryStore([]domain.Document{{ID: "a"}, {ID: "b"}, {ID: "c"}})
	seen := map[string]bool{}
	s.EachDocumentMeta(func(d *domain.Document) bool { seen[d.ID] = true; return true })
	if !reflect.DeepEqual(seen, map[string]bool{"a": true, "b": true, "c": true}) {
		t.Fatalf("seen = %v", seen)
	}
	n := 0
	s.EachDocumentMeta(func(*domain.Document) bool { n++; return n < 2 })
	if n != 2 {
		t.Fatalf("fn was called %d times after it returned false", n)
	}
}
