// Package util provides generic data structures and utilities shared across tools.
package util

import (
	"encoding/gob"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

const (
	chunkThreshold = 500_000
	// maxChunkFiles bounds chunkFiles + Delete probes. Covers writers up to 64 CPUs;
	// raise if you start saving on bigger machines.
	maxChunkFiles = 64
)

func writeGob[T any](path string, data []T) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return gob.NewEncoder(f).Encode(data)
}

func readGob[T any](path string, data *[]T) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return gob.NewDecoder(f).Decode(data)
}

// chunkFiles returns the contiguous chunk file paths for path. If a gap is found
// (any path.N exists past the contiguous run), returns nil so loadChunked won't
// silently concatenate stale leftovers from a previous higher-CPU save.
func chunkFiles(path string) []string {
	var paths []string
	gapFound := false
	for i := 0; i < maxChunkFiles; i++ {
		p := fmt.Sprintf("%s.%d", path, i)
		if _, err := os.Stat(p); err == nil {
			if gapFound {
				return nil
			}
			paths = append(paths, p)
		} else {
			gapFound = true
		}
	}
	return paths
}

func saveChunked[T any](path string, data []T) error {
	chunkCount := runtime.NumCPU()
	chunkSize := (len(data) + chunkCount - 1) / chunkCount
	errs := make([]error, chunkCount)
	var wg sync.WaitGroup
	for i := 0; i < chunkCount; i++ {
		start := i * chunkSize
		end := start + chunkSize
		if start >= len(data) {
			break
		}
		if end > len(data) {
			end = len(data)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = writeGob(fmt.Sprintf("%s.%d", path, i), data[start:end])
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func loadChunked[T any](paths []string) ([]T, error) {
	chunks := make([][]T, len(paths))
	errs := make([]error, len(paths))
	var wg sync.WaitGroup
	for i, p := range paths {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = readGob(p, &chunks[i])
		}()
	}
	wg.Wait()
	var total int
	for i, err := range errs {
		if err != nil {
			return nil, fmt.Errorf("chunk %d: %w", i, err)
		}
		total += len(chunks[i])
	}
	result := make([]T, 0, total)
	for _, chunk := range chunks {
		result = append(result, chunk...)
	}
	return result, nil
}

// Save encodes data to path using gob. Slices larger than chunkThreshold are split
// into NumCPU chunk files for faster parallel loads. Any prior cache (single-file
// or chunked) at this path is removed first so the form on disk always matches the
// new data and Load can't pick up stale leftovers.
func Save[T any](path string, data []T) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	Delete(path)
	if len(data) >= chunkThreshold {
		return saveChunked(path, data)
	}
	return writeGob(path, data)
}

// Load reads a gob-encoded slice from path.
// If chunk files (path.0, path.1, …) exist they are loaded in parallel and concatenated.
func Load[T any](path string) ([]T, error) {
	chunks := chunkFiles(path)
	if len(chunks) > 0 {
		return loadChunked[T](chunks)
	}
	var data []T
	if err := readGob(path, &data); err != nil {
		return nil, err
	}
	return data, nil
}

// Delete removes path and every potential chunk file (probing the full maxChunkFiles
// range so fragmented caches from interrupted writes are cleaned up too).
func Delete(path string) {
	for i := 0; i < maxChunkFiles; i++ {
		os.Remove(fmt.Sprintf("%s.%d", path, i))
	}
	os.Remove(path)
}
