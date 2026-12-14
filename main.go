package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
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
	return runWithArchiveDefaults(ctx, args, out, progress, exportSource, exportDestination)
}

func runWithArchiveDefaults(ctx context.Context, args []string, out, progress io.Writer, archiveSource, archiveDestination string) error {
	options, err := parseRunOptions(args, progress, archiveSource, archiveDestination)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}

	root, err := filepath.Abs(options.source)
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
	if !options.stats {
		target, err = planDestination(root, options.destination)
		if err != nil {
			return err
		}
		excludedDir = filepath.Join(root, ".dtrash")
		if options.sample {
			configuredArchive, err := resolveConfiguredPath(archiveDestination)
			if err != nil {
				return err
			}
			archive, err := canonicalDestination(configuredArchive)
			if err != nil {
				return fmt.Errorf("resolve configured mobile archive: %w", err)
			}
			if withinDirectory(archive, target) || withinDirectory(target, archive) {
				return errors.New("sample destination overlaps the configured mobile archive")
			}
		}
	}
	requiredTools := []string{exifToolCommand, ffprobeCommand}
	if !options.stats {
		requiredTools = append(requiredTools, sqliteCommand, findmntCommand)
	}
	for _, name := range requiredTools {
		if _, err := exec.LookPath(name); err != nil {
			return fmt.Errorf("required tool: %w", err)
		}
	}

	now := time.Now()
	files, traversal, err := scanCollection(ctx, root, excludedDir, options.workers, progress)
	if err != nil {
		return err
	}

	if !options.stats {
		if traversal.issues.count != 0 {
			return fmt.Errorf("source traversal was incomplete (%d errors)", traversal.issues.count)
		}
		fmt.Fprintln(progress, "Reading digiKam catalog...")
		catalog, err := readCatalog(ctx, options.database, root)
		if err != nil {
			return err
		}
		if options.sample {
			return exportSamples(ctx, out, root, target, files, catalog, now)
		}
		if options.export || existingExportState(target) {
			return runIncremental(ctx, out, root, target, files, catalog, now, options.dryRun, options.allowLargePrune)
		}
		return writeExportPlan(out, root, target, files, catalog, now)
	}
	report := newReport(root, now)
	report.traversal = traversal
	for i := range files {
		report.add(&files[i])
	}
	if err := report.write(out); err != nil {
		return err
	}
	if traversal.issues.count != 0 {
		return fmt.Errorf("source traversal was incomplete (%d errors)", traversal.issues.count)
	}
	return nil
}

type runOptions struct {
	stats, dryRun, export, sample bool
	allowLargePrune               bool
	source, destination, database string
	workers                       int
}

func parseRunOptions(args []string, progress io.Writer, archiveSource, archiveDestination string) (runOptions, error) {
	var options runOptions
	flags := flag.NewFlagSet("mobile-media", flag.ContinueOnError)
	flags.SetOutput(progress)
	flags.BoolVar(&options.stats, "stats", false, "analyze the collection read-only")
	flags.BoolVar(&options.dryRun, "dry-run", false, "preview the mobile archive without writing to it")
	flags.BoolVar(&options.export, "export", false, "update the mobile archive")
	flags.BoolVar(&options.sample, "sample-export", false, "export a test collection outside the mobile archive")
	flags.BoolVar(&options.allowLargePrune, "allow-large-prune", false, "allow a reviewed large source deletion during export")
	flags.StringVar(&options.source, "source", "", "source directory (defaults to Pictures for stats and digiKam for archive exports)")
	flags.StringVar(&options.destination, "destination", "", "destination directory (defaults to MobileMedia for archive exports)")
	flags.StringVar(&options.database, "digikam-db", "", "digiKam SQLite catalog (defaults to digikam4.db in the configured collection)")
	flags.IntVar(&options.workers, "workers", defaultWorkers, "maximum concurrent metadata inspection processes")
	flags.Usage = func() {
		fmt.Fprintln(progress, "Usage: mobile-media --stats [--source DIRECTORY] [--workers N]")
		fmt.Fprintln(progress, "       mobile-media --dry-run [--source DIRECTORY] [--destination DIRECTORY] [--digikam-db FILE] [--workers N]")
		fmt.Fprintln(progress, "       mobile-media --export [--source DIRECTORY] [--destination DIRECTORY] [--digikam-db FILE] [--workers N]")
		fmt.Fprintln(progress, "       mobile-media --sample-export --source DIRECTORY --destination DIRECTORY [--digikam-db FILE] [--workers N]")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return options, err
	}
	modes := 0
	for _, selected := range []bool{options.stats, options.dryRun, options.export, options.sample} {
		if selected {
			modes++
		}
	}
	if modes != 1 || flags.NArg() != 0 || options.workers < 1 {
		flags.Usage()
		return options, errors.New("select one mode and use a positive worker count")
	}
	if options.sample && (options.source == "" || options.destination == "") {
		return options, errors.New("--sample-export requires --source and --destination")
	}
	if options.allowLargePrune && !options.export {
		return options, errors.New("--allow-large-prune requires --export")
	}
	var err error
	if (options.dryRun || options.export) && options.destination == "" {
		options.destination, err = resolveConfiguredPath(archiveDestination)
		if err != nil {
			return options, err
		}
	}
	if options.source == "" {
		configuredSource := defaultSource
		if options.dryRun || options.export {
			configuredSource = archiveSource
		}
		options.source, err = resolveConfiguredPath(configuredSource)
		if err != nil {
			return options, err
		}
	}
	if !options.stats && options.database == "" {
		catalogDir, err := resolveConfiguredPath(archiveSource)
		if err != nil {
			return options, err
		}
		options.database = filepath.Join(catalogDir, digikamDBName)
	}
	return options, nil
}

func resolveConfiguredPath(path string) (string, error) {
	if filepath.IsAbs(path) {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, path), nil
}
