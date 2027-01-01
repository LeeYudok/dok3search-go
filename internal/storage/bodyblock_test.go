package storage

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func bodyDoc(id, original, markdown, body string, sections ...string) domain.Document {
	d := domain.Document{ID: id, Title: id, AclScope: domain.PublicScope(), Body: body}
	if markdown != "" {
		d.Markdown = &markdown
	}
	for i, s := range sections {
		d.Sections = append(d.Sections, domain.DocumentSection{SectionID: fmt.Sprint(i), Heading: "h", Anchor: "a", Order: i, LineStart: i + 1, LineEnd: i + 2, Body: s})
	}
	if original != "" {
		d.ContentHash = SHA256Hex([]byte(original))
	}
	return d
}

func bodyDocs() (docs []domain.Document, originals map[string][]byte) {
	long := strings.Repeat("긴 글 long text. ", 400)
	md := "---\ntitle: x\n---\n# One\n" + long + "\n# Two\nsecond\n"
	code := "\npackage main // " + long + "\n\n"
	docs = []domain.Document{
		bodyDoc("code", code, "", strings.TrimSpace(code), strings.TrimSpace(code)),
		bodyDoc("converted", "%PDF", "# Text\n"+long, "Text\n"+long, long, "not in the body", ""),
		bodyDoc("empty", "", "", ""),
		bodyDoc("md", md, md, strings.TrimSpace(md[17:]), long, "second", long),
	}
	return docs, map[string][]byte{"code": []byte(code), "converted": []byte("%PDF"), "md": []byte(md)}
}

func checkBodies(t *testing.T, st *Store, want []domain.Document) {
	t.Helper()
	for _, w := range want {
		got, ok := st.GetDocument(w.ID)
		if !ok {
			t.Fatalf("%s is missing", w.ID)
		}
		if got.Body != w.Body || !reflect.DeepEqual(got.Markdown, w.Markdown) || len(got.Sections) != len(w.Sections) ||
			len(w.Sections) > 0 && !reflect.DeepEqual(got.Sections, w.Sections) {
			t.Errorf("%s: the stored texts differ", w.ID)
		}
	}
}

func TestBodiesReferToTheirOriginals(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	docs, originals := bodyDocs()
	if _, err := st.ReplaceAllBatch(docs, originals, nil); err != nil {
		t.Fatal(err)
	}
	checkBodies(t, st, docs)
	entries, err := readBodyPackBlock(st.packs[0].path, st.packs[0].version, st.packs[0].start, st.packs[0].offsets, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []byte{sourceOriginalBody, sourceMarkdown, sourceNone, sourceOriginal} {
		if got := entries[i].packed[0]; got != want {
			t.Errorf("%s: source kind %d, want %d", entries[i].ID, got, want)
		}
	}
	if st, err = OpenFileStore(dir); err != nil {
		t.Fatal(err)
	}
	checkBodies(t, st, docs)
}

// A damaged original makes the body unreadable. That must be noticed, and the
// next write must not refer to it again.
func TestDamagedOriginalOfABody(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	docs, originals := bodyDocs()
	if _, err := st.ReplaceAllBatch(docs, originals, nil); err != nil {
		t.Fatal(err)
	}
	packs, _ := filepath.Glob(filepath.Join(dir, "originals", "pack-*.dok3"))
	raw, err := os.ReadFile(packs[0])
	if err != nil {
		t.Fatal(err)
	}
	clear(raw[len(origPackMagic)+origRecordHead : st.originals.packs[0].dataEnd])
	if err := os.WriteFile(packs[0], raw, 0o644); err != nil {
		t.Fatal(err)
	}
	load := st.BodyLoader()
	d := domain.Document{ID: "md"}
	if err := load(&d); err == nil || !st.BodiesDamaged() {
		t.Fatalf("load: error %v, damaged %v", err, st.BodiesDamaged())
	}
	if _, err := st.ReplaceAllBatch(docs, originals, nil); err != nil {
		t.Fatal(err)
	}
	checkBodies(t, st, docs)
}

// encodeBodyBlockV1 writes the format of version 1.
func encodeBodyBlockV1(t *testing.T, docs []domain.Document) []byte {
	var raw bytes.Buffer
	w := blockWriter{&raw}
	w.uvarint(uint64(len(docs)))
	for _, d := range docs {
		w.str(d.ID)
		w.str(d.Body)
		if d.Markdown != nil {
			raw.WriteByte(1)
			w.str(*d.Markdown)
		} else {
			raw.WriteByte(0)
		}
		w.uvarint(uint64(len(d.Sections)))
		for _, s := range d.Sections {
			w.str(s.SectionID)
			w.str(s.Heading)
			w.str(s.Anchor)
			for _, n := range []int{s.Order, s.LineStart, s.LineEnd} {
				w.uvarint(uint64(n))
			}
			w.str(s.Body)
		}
	}
	comp, err := (&flateCodec{}).compress(raw.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return comp
}

func TestReadsAndReplacesPacksOfVersion1(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	docs, originals := bodyDocs()
	if _, err := st.ReplaceAllBatch(docs, originals, nil); err != nil {
		t.Fatal(err)
	}
	p := st.packs[0]
	raw, err := os.ReadFile(p.path)
	if err != nil {
		t.Fatal(err)
	}
	block := encodeBodyBlockV1(t, docs)
	raw = append(raw[:p.start], block...)
	raw[7] = bodyPackV1
	binary.LittleEndian.PutUint32(raw[p.start-4:], uint32(len(block)))
	if err := os.WriteFile(p.path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if st, err = OpenFileStore(dir); err != nil {
		t.Fatal(err)
	}
	checkBodies(t, st, docs)

	// A write of one document brings all of them to the new format.
	docs[2].Body = "no longer empty"
	stash, err := st.NewBodyStash()
	if err != nil {
		t.Fatal(err)
	}
	defer stash.Close()
	metas := append([]domain.Document(nil), docs...)
	for i := range metas {
		if i == 2 {
			if err := stash.Put(&metas[i]); err != nil {
				t.Fatal(err)
			}
		} else {
			metas[i] = stripHeavyFields(metas[i])
		}
	}
	if _, err := st.ReplaceChanged(metas, stash.Changed(), stash.Load, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(st.packs) != 1 || st.packs[0].version != bodyPackV2 {
		t.Errorf("%d packs, the first of version %d", len(st.packs), st.packs[0].version)
	}
	checkBodies(t, st, docs)
}
