package agent

import (
	"encoding/gob"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
)

// ParallelVectorStore implements a vector store that uses parallel processing
// for fast, exact k-nearest neighbor searches.
type ParallelVectorStore struct {
	docs     []*Document
	filePath string
	mu       sync.RWMutex
}

// NewParallelVectorStore creates or loads a parallel-processing vector store.
func NewParallelVectorStore(persistDir string) (*ParallelVectorStore, error) {
	if _, err := os.Stat(persistDir); os.IsNotExist(err) {
		if err := os.MkdirAll(persistDir, 0755); err != nil {
			return nil, err
		}
	}

	filePath := filepath.Join(persistDir, "vectors.gob")
	vs := &ParallelVectorStore{
		filePath: filePath,
	}

	if err := vs.load(); err != nil {
		Logger.Warn().Err(err).Msg("Could not load vectors from disk, starting fresh.")
		vs.docs = make([]*Document, 0)
	} else {
		Logger.Info().Int("count", len(vs.docs)).Msg("Vectors loaded from disk.")
	}

	return vs, nil
}

// Add adds a document to the vector store.
func (vs *ParallelVectorStore) Add(doc Document) error {
	vs.mu.Lock()
	defer vs.mu.Unlock()

	if len(doc.Embedding) == 0 {
		return errors.New("document has no embedding")
	}
	vs.docs = append(vs.docs, &doc)
	return nil
}

// Search finds the topK most similar documents using parallel computation.
func (vs *ParallelVectorStore) Search(queryVec []float64, topK int) ([]SearchResult, error) {
	vs.mu.RLock()
	defer vs.mu.RUnlock()

	if len(vs.docs) == 0 {
		return []SearchResult{}, nil
	}

	numWorkers := runtime.NumCPU()
	docCount := len(vs.docs)
	chunkSize := (docCount + numWorkers - 1) / numWorkers
	resultsChan := make(chan []SearchResult, numWorkers)
	var wg sync.WaitGroup

	for i := 0; i < numWorkers; i++ {
		start := i * chunkSize
		end := start + chunkSize
		if end > docCount {
			end = docCount
		}
		if start >= end {
			continue
		}

		wg.Add(1)
		go func(chunk []*Document) {
			defer wg.Done()
			localResults := make([]SearchResult, 0, len(chunk))
			for _, doc := range chunk {
				score := cosineSimilarity(queryVec, doc.Embedding)
				localResults = append(localResults, SearchResult{Doc: *doc, Score: score})
			}
			resultsChan <- localResults
		}(vs.docs[start:end])
	}

	wg.Wait()
	close(resultsChan)

	allResults := make([]SearchResult, 0, docCount)
	for r := range resultsChan {
		allResults = append(allResults, r...)
	}

	sort.Slice(allResults, func(i, j int) bool {
		return allResults[i].Score > allResults[j].Score
	})

	if topK > len(allResults) {
		topK = len(allResults)
	}

	return allResults[:topK], nil
}

// Save persists the documents to disk.
func (vs *ParallelVectorStore) Save() error {
	vs.mu.Lock()
	defer vs.mu.Unlock()

	file, err := os.Create(vs.filePath)
	if err != nil {
		return err
	}
	defer file.Close()

	encoder := gob.NewEncoder(file)
	if err := encoder.Encode(vs.docs); err != nil {
		return err
	}

	Logger.Info().Str("path", vs.filePath).Msg("ParallelVectorStore saved to disk.")
	return nil
}

// load loads the documents from disk.
func (vs *ParallelVectorStore) load() error {
	file, err := os.Open(vs.filePath)
	if err != nil {
		return err
	}
	defer file.Close()

	decoder := gob.NewDecoder(file)
	return decoder.Decode(&vs.docs)
}

// Close closes the vector store and saves data.
func (vs *ParallelVectorStore) Close() error {
	return vs.Save()
}
