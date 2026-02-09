//go:build ignore

// This file is disabled due to missing dependency github.com/nmslib/hnswlib-go
// To enable HNSW vector store, uncomment the build tag and add the dependency:
// go get github.com/nmslib/hnswlib-go

package agent

// import (
// 	"encoding/gob"
// 	"errors"
// 	"math"
// 	"os"
// 	"path/filepath"
// 	"sync"
//
// 	"github.com/nmslib/hnswlib-go"
// )

// HNSWVectorStore implements the VectorStore interface using HNSW for efficient search.
// This implementation is disabled due to missing dependencies.
// type HNSWVectorStore struct {
// 	index    *hnswlib.HnswIndex
// 	docs     map[int64]*Document
// 	nextID   int64
// 	dim      int
// 	filePath string
// 	mu       sync.RWMutex
// }

// NewHNSWVectorStore creates or loads an HNSW-based vector store.
// This function is disabled due to missing dependencies.
// func NewHNSWVectorStore(persistDir string, dim int) (*HNSWVectorStore, error) {
// 	// Implementation would go here
// 	return nil, nil
// }

// HNSWVectorStore implements the VectorStore interface using HNSW for efficient search.
type HNSWVectorStore struct {
	index    *hnswlib.HnswIndex
	docs     map[int64]*Document
	nextID   int64
	dim      int
	filePath string
	mu       sync.RWMutex
}

// NewHNSWVectorStore creates or loads an HNSW-based vector store.
func NewHNSWVectorStore(persistDir string, dim int) (*HNSWVectorStore, error) {
	if _, err := os.Stat(persistDir); os.IsNotExist(err) {
		if err := os.MkdirAll(persistDir, 0755); err != nil {
			return nil, err
		}
	}

	indexPath := filepath.Join(persistDir, "hnsw_index.bin")
	docsPath := filepath.Join(persistDir, "docs.gob")

	vs := &HNSWVectorStore{
		docs:     make(map[int64]*Document),
		nextID:   0,
		dim:      dim,
		filePath: indexPath,
	}

	// Initialize HNSW index with cosine metric
	vs.index = hnswlib.NewHnswIndex("cosine", dim)
	vs.index.Init(100000, 16, 200, 100) // maxElements, M, efConstruction, randomSeed

	if _, err := os.Stat(indexPath); err == nil {
		// Attempt to load existing index
		if err := vs.index.Load(indexPath); err != nil {
			Logger.Error().Err(err).Msg("Failed to load HNSW index, rebuilding.")
		} else {
			Logger.Info().Str("path", indexPath).Msg("HNSW index loaded.")
		}
	}

	// Load documents
	vs.loadDocs(docsPath)

	return vs, nil
}

// Add adds a document to the vector store.
func (vs *HNSWVectorStore) Add(doc Document) error {
	vs.mu.Lock()
	defer vs.mu.Unlock()

	if len(doc.Embedding) != vs.dim {
		return errors.New("embedding dimension mismatch")
	}

	id := vs.nextID
	vs.index.AddPoint(doc.Embedding, id)
	vs.docs[id] = &doc
	vs.nextID++

	// Periodically save the index
	if vs.nextID%1000 == 0 {
		go vs.Save()
	}

	return nil
}

// Search finds the topK most similar documents to the query vector.
func (vs *HNSWVectorStore) Search(queryVec []float64, topK int) ([]SearchResult, error) {
	vs.mu.RLock()
	defer vs.mu.RUnlock()

	if len(vs.docs) == 0 {
		return []SearchResult{}, nil
	}

	// Set ef parameter for search (higher value = more accurate but slower)
	vs.index.SetEf(50)

	// Perform approximate nearest neighbor search
	neighbors, distances := vs.index.SearchKnn(queryVec, topK)

	results := make([]SearchResult, len(neighbors))
	for i, neighborID := range neighbors {
		if doc, ok := vs.docs[neighborID]; ok {
			// Convert distance to similarity (cosine distance -> similarity)
			similarity := 1.0 - distances[i]
			results[i] = SearchResult{
				Doc:   *doc,
				Score: similarity,
			}
		}
	}

	return results, nil
}

// Save persists the index and documents to disk.
func (vs *HNSWVectorStore) Save() error {
	vs.mu.Lock()
	defer vs.mu.Unlock()

	// Save the HNSW index
	if err := vs.index.Save(vs.filePath); err != nil {
		return err
	}

	// Save documents separately
	docsPath := filepath.Join(filepath.Dir(vs.filePath), "docs.gob")
	file, err := os.Create(docsPath)
	if err != nil {
		return err
	}
	defer file.Close()

	encoder := gob.NewEncoder(file)
	if err := encoder.Encode(vs.docs); err != nil {
		return err
	}
	if err := encoder.Encode(&vs.nextID); err != nil {
		return err
	}

	Logger.Info().Str("path", vs.filePath).Msg("HNSWVectorStore saved to disk.")
	return nil
}

// Close closes the vector store and saves data.
func (vs *HNSWVectorStore) Close() error {
	return vs.Save()
}

func (vs *HNSWVectorStore) loadDocs(path string) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()

	decoder := gob.NewDecoder(file)
	if err := decoder.Decode(&vs.docs); err != nil {
		Logger.Error().Err(err).Msg("Failed to decode documents from gob")
		return
	}
	if err := decoder.Decode(&vs.nextID); err != nil {
		Logger.Error().Err(err).Msg("Failed to decode nextID from gob")
		vs.nextID = int64(len(vs.docs))
	}
	Logger.Info().Str("path", path).Int("count", len(vs.docs)).Msg("Documents loaded.")
}
