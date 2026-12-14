package internal

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type exportAction string

const (
	copyOriginal exportAction = "COPY"
	reducePhoto  exportAction = "JPEG"
	reduceVideo  exportAction = "VIDEO"
	blocked      exportAction = "BLOCKED"
)

type exportEntry struct {
	source, target string
	metadata       catalogMetadata
	kind           mediaKind
	shortEdge      int
	action         exportAction
	date           time.Time
	reason         string
}

func planDestination(source, destination string) (string, error) {
	canonical, err := canonicalDestination(destination)
	if err != nil {
		return "", err
	}
	if withinDirectory(source, canonical) || withinDirectory(canonical, source) {
		return "", fmt.Errorf("source and destination overlap: %q and %q", source, canonical)
	}
	return canonical, nil
}

func canonicalDestination(destination string) (string, error) {
	target, err := filepath.Abs(destination)
	if err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(target)
	if errors.Is(err, fs.ErrNotExist) {
		parent, parentErr := canonicalDestination(filepath.Dir(target))
		if parentErr != nil {
			return "", fmt.Errorf("resolve destination parent: %w", parentErr)
		}
		canonical = filepath.Join(parent, filepath.Base(target))
	} else if err != nil {
		return "", fmt.Errorf("resolve destination: %w", err)
	}

	info, err := os.Lstat(canonical)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return canonical, nil
	case err != nil:
		return "", fmt.Errorf("inspect destination: %w", err)
	case !info.IsDir():
		return "", fmt.Errorf("destination is not a directory: %q", canonical)
	default:
		return canonical, nil
	}
}

func withinDirectory(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func buildExportPlan(root string, files []mediaFile, catalog map[string]catalogMetadata, now time.Time) ([]exportEntry, error) {
	cutoff := retentionCutoff(now)
	var entries []exportEntry
	for i := range files {
		file := &files[i]
		if file.kind != photo && file.kind != video {
			continue
		}
		relative, err := filepath.Rel(root, file.path)
		if err != nil {
			return nil, err
		}
		metadata, found := catalog[file.path]
		entries = append(entries, classifyExport(relative, file, metadata, found, cutoff, now))
	}
	assignExportTargets(entries)
	slices.SortStableFunc(entries, func(a, b exportEntry) int {
		return cmp.Compare(a.kind, b.kind)
	})
	return entries, nil
}

func classifyExport(relative string, file *mediaFile, metadata catalogMetadata, found bool, cutoff, now time.Time) exportEntry {
	entry := exportEntry{source: relative, kind: file.kind, shortEdge: min(file.width, file.height), action: blocked}
	switch {
	case file.format == "Unknown" || file.kind == video && (file.codec == "" || file.codec == "unknown"):
		entry.reason = "could not identify media"
	case !found:
		entry.reason = "missing from digiKam catalog"
	default:
		entry.metadata = metadata
		entry.date = parseDate(metadata.Date, now.Location())
		if entry.date.IsZero() || entry.date.After(now) {
			entry.reason = "digiKam catalog has no usable capture date"
			break
		}
		entry.action, entry.target = copyOriginal, relative
		if file.needsConversion(entry.date.Before(cutoff)) {
			stem := strings.TrimSuffix(relative, filepath.Ext(relative))
			if file.kind == video {
				entry.action, entry.target = reduceVideo, stem+"."+videoContainer
			} else {
				entry.action, entry.target = reducePhoto, stem+photoExtension
			}
		}
	}
	return entry
}

func (file *mediaFile) needsConversion(older bool) bool {
	return ((file.kind == photo || file.kind == video) && older) || file.oversizedVideo()
}

func (file *mediaFile) oversizedVideo() bool {
	return file.kind == video && file.bytes > largeVideoBytes
}

func assignExportTargets(entries []exportEntry) {
	reserved := make(map[string]bool)
	directories := make(map[string]bool)
	for _, entry := range entries {
		reserved[strings.ToLower(entry.target)] = true
		for dir := filepath.Dir(entry.source); dir != "."; dir = filepath.Dir(dir) {
			directories[strings.ToLower(dir)] = true
		}
	}

	assigned := make(map[string]bool)
	// Give copies first claim to their original names, then assign conversions
	// in source order. Keep spare names clear of every natural destination.
	for _, action := range []exportAction{copyOriginal, reducePhoto, reduceVideo} {
		for i := range entries {
			entry := &entries[i]
			if entry.action != action {
				continue
			}
			target := strings.ToLower(entry.target)
			if assigned[target] || directories[target] {
				ext := filepath.Ext(entry.target)
				for suffix := 1; ; suffix++ {
					alternate := entry.source + ext
					if suffix > 1 {
						alternate = fmt.Sprintf("%s-%d%s", entry.source, suffix, ext)
					}
					key := strings.ToLower(alternate)
					if !reserved[key] && !assigned[key] && !directories[key] {
						entry.target, target = alternate, key
						break
					}
				}
			}
			assigned[target] = true
		}
	}
}

func destinationConflict(root, relative string) (string, error) {
	parts := strings.Split(relative, string(filepath.Separator))
	path := root
	for i, part := range parts {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return "", nil
		case err != nil:
			return "", fmt.Errorf("inspect destination %q: %w", path, err)
		case i == len(parts)-1:
			return "destination already exists", nil
		case !info.IsDir():
			return "destination parent is not a directory", nil
		}
	}
	return "", nil
}

func writeExportPlan(out io.Writer, source, destination string, files []mediaFile, catalog map[string]catalogMetadata, now time.Time) error {
	entries, err := buildExportPlan(source, files, catalog, now)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(out)
	fmt.Fprintf(w, "mobile-media export preview\nSource: %s\nDestination: %s\n\n", source, destination)
	counts := make(map[exportAction]int)
	for _, entry := range entries {
		if entry.action != blocked {
			reason, err := destinationConflict(destination, entry.target)
			if err != nil {
				return err
			}
			if reason != "" {
				entry.action, entry.reason = blocked, reason
			}
		}
		counts[entry.action]++
		if entry.action == blocked {
			fmt.Fprintf(w, "BLOCKED %q: %s\n", entry.source, entry.reason)
		} else {
			fmt.Fprintf(w, "%s %q -> %q (%s)\n", entry.action, entry.source, entry.target, entry.date.Format(time.RFC3339))
		}
	}
	fmt.Fprintf(w, "\nCopy: %d | JPEG: %d | Video: %d | Blocked: %d\n",
		counts[copyOriginal], counts[reducePhoto], counts[reduceVideo], counts[blocked])
	return w.Flush()
}
