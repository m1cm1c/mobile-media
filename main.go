package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, progress io.Writer) error {
	flags := flag.NewFlagSet("mobile-media", flag.ContinueOnError)
	flags.SetOutput(progress)
	stats := flags.Bool("stats", false, "analyze the collection read-only")
	dryRun := flags.Bool("dry-run", false, "preview the mobile archive without writing to it")
	export := flags.Bool("export", false, "update the mobile archive")
	sample := flags.Bool("sample-export", false, "export a test collection outside the mobile archive")
	allowLargePrune := flags.Bool("allow-large-prune", false, "allow a reviewed large source deletion during export")
	source := flags.String("source", "", "source directory (defaults to Pictures for stats and digiKam for dry runs)")
	destination := flags.String("destination", "", "destination directory (defaults to MobileMedia for dry runs)")
	workers := flags.Int("workers", defaultWorkers, "maximum concurrent metadata inspection processes")
	flags.Usage = func() {
		fmt.Fprintln(progress, "Usage: mobile-media --stats [--source DIRECTORY] [--workers N]")
		fmt.Fprintln(progress, "       mobile-media --dry-run [--source DIRECTORY] [--destination DIRECTORY] [--workers N]")
		fmt.Fprintln(progress, "       mobile-media --export [--source DIRECTORY] [--destination DIRECTORY] [--workers N]")
		fmt.Fprintln(progress, "       mobile-media --sample-export --source DIRECTORY --destination DIRECTORY [--workers N]")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	modes := 0
	for _, selected := range []bool{*stats, *dryRun, *export, *sample} {
		if selected {
			modes++
		}
	}
	if modes != 1 || flags.NArg() != 0 || *workers < 1 {
		flags.Usage()
		return errors.New("select one mode and use a positive worker count")
	}
	if *sample && (*source == "" || *destination == "") {
		return errors.New("--sample-export requires --source and --destination")
	}
	if *allowLargePrune && !*export {
		return errors.New("--allow-large-prune requires --export")
	}
	if (*dryRun || *export) && *destination == "" {
		*destination = exportDestination
	}
	if *source == "" {
		*source = defaultSource
		if *dryRun || *export {
			*source = exportSource
		}
	}
	root, err := filepath.Abs(*source)
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("resolve source: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return fmt.Errorf("read source: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("source is not a directory: %s", root)
	}
	var target, excludedDir string
	if !*stats {
		target, err = planDestination(root, *destination)
		if err != nil {
			return err
		}
		excludedDir = filepath.Join(root, ".dtrash")
		if *sample {
			archive, err := canonicalDestination(exportDestination)
			if err != nil {
				return fmt.Errorf("resolve configured mobile archive: %w", err)
			}
			if withinDirectory(archive, target) || withinDirectory(target, archive) {
				return errors.New("sample destination overlaps the configured mobile archive")
			}
		}
	}
	for _, name := range []string{exifToolCommand, ffprobeCommand} {
		if _, err := exec.LookPath(name); err != nil {
			return fmt.Errorf("required for media inspection: %w", err)
		}
	}

	now := time.Now()
	report := newReport(root, now)
	fmt.Fprintln(progress, "Enumerating regular files...")
	files, err := inventory(ctx, root, excludedDir, &report)
	if err != nil {
		return err
	}
	batches := makeBatches(files)
	if err := inspectParallel(ctx, "Reading file metadata", len(batches), *workers, progress, func(i int) {
		readMetadata(ctx, batches[i])
	}); err != nil {
		return err
	}

	var videos []*mediaFile
	for i := range files {
		if files[i].kind == video {
			videos = append(videos, &files[i])
		}
	}
	if err := inspectParallel(ctx, "Inspecting video streams", len(videos), *workers, progress, func(i int) {
		readVideo(ctx, videos[i])
	}); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if !*stats {
		if report.walkIssues.count != 0 {
			return fmt.Errorf("source traversal was incomplete (%d errors)", report.walkIssues.count)
		}
		if *sample {
			return exportSamples(ctx, out, root, target, files, now)
		}
		if *export || existingExportState(target) {
			return runIncremental(ctx, out, root, target, files, now, *dryRun, *allowLargePrune)
		}
		return writeExportPlan(out, root, target, files, now)
	}
	for i := range files {
		report.add(&files[i])
	}
	if err := report.write(out); err != nil {
		return err
	}
	if report.walkIssues.count != 0 {
		return fmt.Errorf("source traversal was incomplete (%d errors)", report.walkIssues.count)
	}
	return nil
}

func inventory(ctx context.Context, root, excludedDir string, report *collectionReport) ([]mediaFile, error) {
	var files []mediaFile
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if path == root {
				return walkErr
			}
			report.walkIssues.add(path, walkErr.Error())
			return nil
		}
		if entry.IsDir() {
			if path == excludedDir {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			report.skipped++
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			report.walkIssues.add(path, err.Error())
			return nil
		}
		if !info.Mode().IsRegular() {
			report.skipped++
			return nil
		}
		files = append(files, mediaFile{path: path, bytes: info.Size(), modified: info.ModTime()})
		return nil
	})
	return files, err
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
