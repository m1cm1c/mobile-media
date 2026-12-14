package internal

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

type traversalStats struct {
	skipped int
	issues  issues
}

func scanCollection(ctx context.Context, root, excludedDir string, workers int, progress io.Writer) ([]mediaFile, traversalStats, error) {
	fmt.Fprintln(progress, "Enumerating regular files...")
	files, traversal, err := inventory(ctx, root, excludedDir)
	if err != nil {
		return nil, traversalStats{}, err
	}
	batches := makeBatches(files)
	if err := inspectParallel(ctx, "Reading file metadata", len(batches), workers, progress, func(i int) {
		readMetadata(ctx, batches[i])
	}); err != nil {
		return nil, traversalStats{}, err
	}

	var videos []*mediaFile
	for i := range files {
		if files[i].kind == video {
			videos = append(videos, &files[i])
		}
	}
	if err := inspectParallel(ctx, "Inspecting video streams", len(videos), workers, progress, func(i int) {
		readVideo(ctx, videos[i])
	}); err != nil {
		return nil, traversalStats{}, err
	}
	if err := ctx.Err(); err != nil {
		return nil, traversalStats{}, err
	}
	return files, traversal, nil
}

func inventory(ctx context.Context, root, excludedDir string) ([]mediaFile, traversalStats, error) {
	var files []mediaFile
	var traversal traversalStats
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if path == root {
				return walkErr
			}
			traversal.issues.add(path, walkErr.Error())
			return nil
		}
		if entry.IsDir() {
			if path == excludedDir {
				return filepath.SkipDir
			}
			return nil
		}
		if extension(path) == "xmp" {
			return nil
		}
		if !entry.Type().IsRegular() {
			traversal.skipped++
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			traversal.issues.add(path, err.Error())
			return nil
		}
		if !info.Mode().IsRegular() {
			traversal.skipped++
			return nil
		}
		files = append(files, mediaFile{path: path, bytes: info.Size(), modified: info.ModTime()})
		return nil
	})
	return files, traversal, err
}

func inspectParallel(ctx context.Context, label string, total, workers int, progress io.Writer, inspect func(int)) error {
	fmt.Fprintf(progress, "%s (%d)\n", label, total)
	var next, done atomic.Int64
	var group sync.WaitGroup
	for range min(workers, total) {
		group.Add(1)
		go func() {
			defer group.Done()
			for ctx.Err() == nil {
				i := int(next.Add(1) - 1)
				if i >= total {
					return
				}
				inspect(i)
				done.Add(1)
			}
		}()
	}

	finished := make(chan struct{})
	go func() {
		group.Wait()
		close(finished)
	}()
	ticker := time.NewTicker(progressInterval)
	defer ticker.Stop()
	for {
		select {
		case <-finished:
			fmt.Fprintf(progress, "%s: %d/%d\n", label, done.Load(), total)
			return ctx.Err()
		case <-ticker.C:
			fmt.Fprintf(progress, "%s: %d/%d\n", label, done.Load(), total)
		}
	}
}
