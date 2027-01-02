//go:build unix

package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
)

// grow repeats the documents under c000/, c001/, ... until there are n of them.
// Every file gets a marker of its own, so that no two are the same.
func grow(args []string) error {
	fl := flag.NewFlagSet("grow", flag.ExitOnError)
	src := fl.String("src", "", "directory of Markdown documents")
	out := fl.String("out", "", "new directory for the copies")
	n := fl.Int("n", 100000, "number of documents to write")
	_ = fl.Parse(args)
	if *src == "" || *out == "" || *n < 1 {
		return fmt.Errorf("grow needs -src, -out and -n")
	}
	type document struct{ path, text string }
	var docs []document
	if err := eachDocument(*src, func(path, text string) error {
		docs = append(docs, document{path, text})
		return nil
	}); err != nil {
		return err
	}
	if len(docs) == 0 {
		return fmt.Errorf("no documents in %s", *src)
	}
	if err := os.Mkdir(*out, 0o755); err != nil {
		return err
	}
	for i := range *n {
		d, c := docs[i%len(docs)], i/len(docs)
		file := filepath.Join(*out, fmt.Sprintf("c%03d", c), filepath.FromSlash(d.path))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(file, fmt.Appendf(nil, "%s\n\nmarkerq%07dz\n", d.text, i), 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("%d documents from %d\n", *n, len(docs))
	return nil
}

var copyRE = regexp.MustCompile(`^c\d{3}/`)

// originals names the documents that the paths are copies of, each once: the
// copies of one document must not take the places of the others.
func originals(paths []string) []string {
	var out []string
	for _, p := range paths {
		if p = copyRE.ReplaceAllString(p, ""); !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}
