package main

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
	sidecar        string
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

func buildExportPlan(root string, files []mediaFile, now time.Time) ([]exportEntry, error) {
	sidecars := make(map[string]*mediaFile)
	for i := range files {
		file := &files[i]
		if extension(file.path) == "xmp" {
			sidecars[strings.TrimSuffix(file.path, filepath.Ext(file.path))] = file
		}
	}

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
		entries = append(entries, classifyExport(relative, file, sidecars[file.path], cutoff, now))
	}
	assignExportTargets(entries)
	slices.SortStableFunc(entries, func(a, b exportEntry) int {
		return cmp.Compare(a.kind, b.kind)
	})
	return entries, nil
}

func classifyExport(relative string, file, sidecar *mediaFile, cutoff, now time.Time) exportEntry {
	entry := exportEntry{source: relative, kind: file.kind, shortEdge: min(file.width, file.height), action: blocked}
	switch {
	case file.format == "Unknown" || file.kind == video && (file.codec == "" || file.codec == "unknown"):
		entry.reason = "could not identify media"
	case sidecar == nil:
		entry.reason = "missing filename.ext.xmp sidecar"
	case sidecar.format != "XMP":
		entry.reason = "could not read XMP sidecar"
	default:
		entry.sidecar = sidecar.path
		entry.date = sidecarCaptureDate(sidecar, now)
		if entry.date.IsZero() {
			entry.reason = "sidecar has no usable capture date"
			break
		}
		entry.action, entry.target = copyOriginal, relative
		if file.kind == video && (entry.date.Before(cutoff) || file.bytes > largeVideoBytes) {
			entry.action = reduceVideo
			entry.target = strings.TrimSuffix(relative, filepath.Ext(relative)) + "." + videoContainer
		} else if file.kind == photo && entry.date.Before(cutoff) {
			entry.action = reducePhoto
			entry.target = strings.TrimSuffix(relative, filepath.Ext(relative)) + photoExtension
		}
	}
	return entry
}

func sidecarCaptureDate(sidecar *mediaFile, now time.Time) time.Time {
	for _, candidate := range sidecar.dates {
		if candidate.label == "XMP capture" {
			if date := parseDate(candidate.value, now.Location()); !date.IsZero() && !date.After(now) {
				return date
			}
		}
	}
	return time.Time{}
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

func writeExportPlan(out io.Writer, source, destination string, files []mediaFile, now time.Time) error {
	entries, err := buildExportPlan(source, files, now)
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
