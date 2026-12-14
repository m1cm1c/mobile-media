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
	flags := flag.NewFlagSet("mobile-media", flag.ContinueOnError)
	flags.SetOutput(progress)
	stats := flags.Bool("stats", false, "analyze the collection read-only")
	dryRun := flags.Bool("dry-run", false, "preview the mobile archive without writing to it")
	export := flags.Bool("export", false, "update the mobile archive")
	sample := flags.Bool("sample-export", false, "export a test collection outside the mobile archive")
	allowLargePrune := flags.Bool("allow-large-prune", false, "allow a reviewed large source deletion during export")
	source := flags.String("source", "", "source directory (defaults to Pictures for stats and digiKam for archive exports)")
	destination := flags.String("destination", "", "destination directory (defaults to MobileMedia for archive exports)")
	database := flags.String("digikam-db", "", "digiKam SQLite catalog (defaults to digikam4.db in the configured collection)")
	workers := flags.Int("workers", defaultWorkers, "maximum concurrent metadata inspection processes")
	flags.Usage = func() {
		fmt.Fprintln(progress, "Usage: mobile-media --stats [--source DIRECTORY] [--workers N]")
		fmt.Fprintln(progress, "       mobile-media --dry-run [--source DIRECTORY] [--destination DIRECTORY] [--digikam-db FILE] [--workers N]")
		fmt.Fprintln(progress, "       mobile-media --export [--source DIRECTORY] [--destination DIRECTORY] [--digikam-db FILE] [--workers N]")
		fmt.Fprintln(progress, "       mobile-media --sample-export --source DIRECTORY --destination DIRECTORY [--digikam-db FILE] [--workers N]")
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
	var err error
	if (*dryRun || *export) && *destination == "" {
		*destination, err = resolveConfiguredPath(archiveDestination)
		if err != nil {
			return err
		}
	}
	if *source == "" {
		configuredSource := defaultSource
		if *dryRun || *export {
			configuredSource = archiveSource
		}
		*source, err = resolveConfiguredPath(configuredSource)
		if err != nil {
			return err
		}
	}
	if !*stats && *database == "" {
		catalogDir, err := resolveConfiguredPath(archiveSource)
		if err != nil {
			return err
		}
		*database = filepath.Join(catalogDir, digikamDBName)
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
	if !*stats {
		requiredTools = append(requiredTools, sqliteCommand, findmntCommand)
	}
	for _, name := range requiredTools {
		if _, err := exec.LookPath(name); err != nil {
			return fmt.Errorf("required tool: %w", err)
		}
	}

	now := time.Now()
	files, traversal, err := scanCollection(ctx, root, excludedDir, *workers, progress)
	if err != nil {
		return err
	}

	if !*stats {
		if traversal.issues.count != 0 {
			return fmt.Errorf("source traversal was incomplete (%d errors)", traversal.issues.count)
		}
		fmt.Fprintln(progress, "Reading digiKam catalog...")
		catalog, err := readCatalog(ctx, *database, root)
		if err != nil {
			return err
		}
		if *sample {
			return exportSamples(ctx, out, root, target, files, catalog, now)
		}
		if *export || existingExportState(target) {
			return runIncremental(ctx, out, root, target, files, catalog, now, *dryRun, *allowLargePrune)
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
