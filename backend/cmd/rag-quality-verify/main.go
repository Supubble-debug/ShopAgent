// Verifies hand-authored evaluation sources using the production splitter. No DB/LLM calls.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
	"os"
	"strings"
	"unicode/utf8"
)

type fact struct {
	ID      string `json:"fact_id"`
	Support string `json:"support_text"`
}
type document struct {
	Key     string `json:"document_key"`
	Title   string `json:"title"`
	Type    string `json:"doc_type"`
	Content string `json:"content"`
	Hash    string `json:"content_sha256"`
	Facts   []fact `json:"facts"`
}

func main() {
	input := flag.String("documents", "../quality/data/eval/rag_quality_v1/documents.json", "source documents")
	output := flag.String("output", "../quality/data/eval/rag_quality_v1/verified.json", "verification output")
	flag.Parse()
	raw, err := os.ReadFile(*input)
	must(err)
	var docs []document
	must(json.Unmarshal(raw, &docs))
	out := []map[string]any{}
	for _, d := range docs {
		hash := sha256.Sum256([]byte(d.Content))
		if hex.EncodeToString(hash[:]) != d.Hash {
			panic("source hash mismatch: " + d.Key)
		}
		chunks := rag.SplitDocument(d.Title, d.Content, d.Type)
		if len(chunks) != 2 {
			panic("expected two chunks: " + d.Key)
		}
		cs := []map[string]any{}
		for i, c := range chunks {
			cs = append(cs, map[string]any{"chunk_index": i, "title": c.Title, "content": c.Content, "snippet": c.Snippet, "content_chars": utf8.RuneCountInString(c.Content)})
		}
		fs := []map[string]any{}
		for _, f := range d.Facts {
			at := strings.Index(d.Content, f.Support)
			if at < 0 {
				panic("unsupported fact: " + f.ID)
			}
			indices := []int{}
			for i, c := range chunks {
				if strings.Contains(c.Content, f.Support) {
					indices = append(indices, i)
				}
			}
			if len(indices) == 0 {
				panic("support split/lost: " + f.ID)
			}
			fs = append(fs, map[string]any{"fact_id": f.ID, "support_text": f.Support, "document_start_character": utf8.RuneCountInString(d.Content[:at]) + 1, "chunk_indices": indices})
		}
		if utf8.RuneCountInString(chunks[0].Content) != 600 {
			panic("first chunk length")
		}
		out = append(out, map[string]any{"document_key": d.Key, "content_sha256": d.Hash, "chunks": cs, "facts": fs, "verified": true})
	}
	payload, err := json.MarshalIndent(map[string]any{"method": "production rag.SplitDocument; sha256; exact source support; no model call", "documents": out}, "", "  ")
	must(err)
	must(os.WriteFile(*output, append(payload, '\n'), 0644))
	fmt.Printf("verified %d documents with production splitter\n", len(docs))
}
func must(err error) {
	if err != nil {
		panic(err)
	}
}
