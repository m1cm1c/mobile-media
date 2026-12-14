package internal

import (
	"context"
	"encoding/json"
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

type desiredExport struct {
	exportEntry
	record managedExport
}

type exportChange struct {
	action        string
	target        string
	desired       *desiredExport
	before        *managedOutput
	reuse         *managedExport
	deletedSource string
}

func runIncremental(ctx context.Context, out io.Writer, source, destination string, files []mediaFile, catalog map[string]catalogMetadata, now time.Time, readOnly, allowLargePrune bool) error {
	entries, err := buildExportPlan(source, files, catalog, now)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return errors.New("source contains no exportable media; archive was left untouched")
	}
	desired, err := describeDesiredExports(ctx, source, files, entries)
	if err != nil {
		return err
	}
	state := exportStatePath(destination)
	if withinDirectory(source, state) || withinDirectory(state, source) {
		return errors.New("export state directory overlaps the source")
	}
	store, err := openIncrementalArchive(state, source, destination, readOnly)
	if err != nil {
		return err
	}
	defer store.Close()

	if err := recoverExportTransaction(state, destination, readOnly); err != nil {
		return err
	}
	records, err := loadRecords(state)
	if err != nil {
		return err
	}
	changes, unchanged, lost, err := planIncremental(ctx, source, destination, desired, records)
	if err != nil {
		return err
	}
	largePrune := lost >= largePruneMinFiles && lost*100 > len(records)*largePrunePercent
	if largePrune && !readOnly && !allowLargePrune {
		return fmt.Errorf("%d previously exported source files are missing; review --dry-run before allowing a large prune", lost)
	}
	if readOnly {
		if largePrune {
			fmt.Fprintf(out, "Large prune requires approval: %d missing source files.\n", lost)
		}
		for _, change := range changes {
			fmt.Fprintf(out, "%s %q\n", change.action, change.target)
		}
		_, err := fmt.Fprintf(out, "Changes: %d | Unchanged: %d\n", len(changes), unchanged)
		return err
	}

	parent, err := os.OpenRoot(filepath.Dir(destination))
	if err != nil {
		return err
	}
	defer parent.Close()
	var archive archiveIdentity
	if err := readStateJSON(filepath.Join(state, "archive.json"), &archive); err != nil {
		return err
	}
	for _, change := range changes {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := applyExportChange(ctx, parent, state, archive, change); err != nil {
			return fmt.Errorf("%s %q: %w", change.action, change.target, err)
		}
		if _, err := fmt.Fprintf(out, "%s %q\n", change.action, change.target); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(out, "Changes: %d | Unchanged: %d\n", len(changes), unchanged)
	return err
}

func openIncrementalArchive(state, source, destination string, readOnly bool) (*os.File, error) {
	info, err := os.Lstat(state)
	if errors.Is(err, fs.ErrNotExist) && !readOnly {
		if err := os.MkdirAll(state, 0700); err != nil {
			return nil, err
		}
		info, err = os.Lstat(state)
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("export state is not a directory: %q", state)
	}
	lock, err := lockExportState(state, readOnly)
	if err != nil {
		return nil, err
	}
	if err := checkArchiveIdentity(state, source, destination, readOnly); err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}

func checkArchiveIdentity(state, source, destination string, readOnly bool) error {
	path := filepath.Join(state, "archive.json")
	var stored archiveIdentity
	err := readStateJSON(path, &stored)
	first := errors.Is(err, fs.ErrNotExist) && !readOnly
	if err != nil && !first {
		return err
	}
	if first {
		if err := os.MkdirAll(destination, 0755); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(state, "records"), 0700); err != nil {
			return err
		}
		records, err := os.ReadDir(filepath.Join(state, "records"))
		if err != nil {
			return err
		}
		if len(records) != 0 {
			return errors.New("archive identity is missing but ownership records exist")
		}
	}
	actual, err := identifyArchive(source, destination)
	if err != nil {
		return err
	}
	if first {
		return writeStateJSON(path, actual)
	}
	if actual != stored {
		return errors.New("export source or destination identity changed; refusing to reuse archive state")
	}
	return nil
}

func identifyArchive(source, destination string) (archiveIdentity, error) {
	sourceInfo, err := os.Lstat(source)
	if err != nil {
		return archiveIdentity{}, fmt.Errorf("check export source: %w", err)
	}
	destinationInfo, err := os.Lstat(destination)
	if err != nil {
		return archiveIdentity{}, fmt.Errorf("check mobile archive: %w", err)
	}
	if !sourceInfo.IsDir() || !destinationInfo.IsDir() {
		return archiveIdentity{}, errors.New("archive source and destination must be directories")
	}
	return archiveIdentity{1, source, destination, identity(sourceInfo), identity(destinationInfo)}, nil
}

func describeDesiredExports(ctx context.Context, source string, files []mediaFile, entries []exportEntry) ([]desiredExport, error) {
	scanned := make(map[string]*mediaFile, len(files))
	for i := range files {
		scanned[files[i].path] = &files[i]
	}
	desired := make([]desiredExport, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if entry.action == blocked {
			return nil, fmt.Errorf("cannot export %q: %s", entry.source, entry.reason)
		}
		path := filepath.Join(source, entry.source)
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		file := scanned[path]
		if file == nil || info.Size() != file.bytes || !info.ModTime().Equal(file.modified) {
			return nil, fmt.Errorf("source changed during inspection: %q", path)
		}
		input, err := readExportInputs(source, entry)
		if err != nil {
			return nil, err
		}
		desired = append(desired, desiredExport{entry, input})
	}
	return desired, nil
}

func readExportInputs(source string, entry exportEntry) (managedExport, error) {
	path := filepath.Join(source, entry.source)
	info, err := os.Lstat(path)
	if err != nil {
		return managedExport{}, err
	}
	if !info.Mode().IsRegular() {
		return managedExport{}, fmt.Errorf("source media is not a regular file: %q", path)
	}
	metadata, err := json.Marshal(struct {
		CaptureTime time.Time
		catalogMetadata
	}{entry.date, entry.metadata})
	if err != nil {
		return managedExport{}, err
	}
	metadataHash := digest(metadata)
	if entry.metadata.Altitude != nil && (entry.metadata.Latitude == nil || entry.metadata.Longitude == nil) {
		// Refresh copies written before altitude could be exported on its own.
		metadataHash = "altitude-v1:" + metadataHash
	}
	profile := "original-v1"
	switch entry.action {
	case reducePhoto:
		profile = fmt.Sprintf("jpeg-v1:%d:%d", photoLongestEdge, photoJPEGQuality)
	case reduceVideo:
		profile = fmt.Sprintf("video-v1:%s:%s:%s:%s:%d:%d:%d:%d:%d", videoContainer, videoEncoder,
			videoPreset, videoAudioEncoder, videoLongEdge, videoShortEdge, videoBitrateKbps,
			audioBitrateKbps, x265CutreeMinEdge)
	}
	return managedExport{Source: entry.source, Target: entry.target, Action: entry.action,
		Profile: profile, Media: stamp(info), Metadata: metadataHash}, nil
}

func sameEncoding(a, b managedExport) bool {
	return a.Action == b.Action && a.Profile == b.Profile && a.Media == b.Media
}

func planIncremental(ctx context.Context, source, destination string, desired []desiredExport, records map[string]managedExport) ([]exportChange, int, int, error) {
	currentTargets := make(map[string]bool)
	currentSources := make(map[string]bool)
	for _, item := range desired {
		currentTargets[item.target] = true
		currentSources[item.source] = true
	}
	var stale []string
	for target := range records {
		if !currentTargets[target] {
			stale = append(stale, target)
		}
	}
	slices.Sort(stale)

	changes, unchanged, err := planDesiredChanges(ctx, destination, desired, records, stale)
	if err != nil {
		return nil, 0, 0, err
	}
	// Relocations may reuse outputs that the removal pass will delete.
	changes, lost, err := appendStaleRemovals(ctx, source, destination, changes, stale, records, currentSources)
	if err != nil {
		return nil, 0, 0, err
	}
	return changes, unchanged, lost, nil
}

func planDesiredChanges(ctx context.Context, destination string, desired []desiredExport, records map[string]managedExport, stale []string) ([]exportChange, int, error) {
	staleByMedia := make(map[fileStamp][]string)
	for _, target := range stale {
		record := records[target]
		staleByMedia[record.Media] = append(staleByMedia[record.Media], target)
	}

	var changes []exportChange
	unchanged := 0
	for i := range desired {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		item := &desired[i]
		old, owned := records[item.target]
		stamp, err := outputStamp(destination, item.target)
		if err != nil {
			return nil, 0, err
		}
		if stamp != nil && !owned {
			return nil, 0, fmt.Errorf("destination already exists and is not owned: %q", item.target)
		}
		sameMedia := owned && sameEncoding(old, item.record)
		previous := stamp != nil && *stamp == old.Output.Stamp
		if previous && sameMedia && old.Metadata == item.record.Metadata && old.Source == item.source {
			unchanged++
			continue
		}
		before, err := checkManagedOutput(destination, item.target, old, stamp)
		if err != nil {
			return nil, 0, err
		}
		change := exportChange{action: string(item.action), target: item.target, desired: item, before: before}
		if before != nil && sameMedia {
			change.action, change.reuse = "METADATA", &old
		} else {
			for _, target := range staleByMedia[item.record.Media] {
				candidate := records[target]
				if sameEncoding(candidate, item.record) {
					stamp, err := outputStamp(destination, target)
					if err != nil {
						return nil, 0, err
					}
					if stamp != nil {
						change.action, change.reuse = "RELOCATE", &candidate
						break
					}
				}
			}
		}
		changes = append(changes, change)
	}
	return changes, unchanged, nil
}

func appendStaleRemovals(ctx context.Context, source, destination string, changes []exportChange, stale []string, records map[string]managedExport, currentSources map[string]bool) ([]exportChange, int, error) {
	lost := 0
	for _, target := range stale {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		record := records[target]
		change := exportChange{action: "REMOVE", target: target}
		if !currentSources[record.Source] {
			_, err := os.Lstat(filepath.Join(source, record.Source))
			if !errors.Is(err, fs.ErrNotExist) {
				if err != nil {
					return nil, 0, err
				}
				return nil, 0, fmt.Errorf("previously exported source %q is still present but could not be planned", record.Source)
			}
			lost++
			change.deletedSource = record.Source
		}
		stamp, err := outputStamp(destination, target)
		if err != nil {
			return nil, 0, err
		}
		before, err := checkManagedOutput(destination, target, record, stamp)
		if err != nil {
			return nil, 0, err
		}
		change.before = before
		changes = append(changes, change)
	}
	return changes, lost, nil
}

func outputStamp(destination, relative string) (*fileStamp, error) {
	path := destination
	parts := strings.Split(relative, string(filepath.Separator))
	for i, part := range parts {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, nil
		case err != nil:
			return nil, err
		case i == len(parts)-1 && info.Mode().IsRegular():
			value := stamp(info)
			return &value, nil
		case i < len(parts)-1 && info.IsDir():
			continue
		default:
			return nil, fmt.Errorf("destination path is obstructed: %q", path)
		}
	}
	return nil, nil
}

func currentOutput(destination, target string) (*managedOutput, error) {
	expected, err := outputStamp(destination, target)
	if err != nil || expected == nil {
		return nil, err
	}
	output, err := fingerprint(filepath.Join(destination, target))
	if err != nil {
		return nil, err
	}
	if output.Stamp != *expected {
		return nil, fmt.Errorf("destination %q changed while checking it", target)
	}
	return &output, nil
}

func checkManagedOutput(destination, target string, old managedExport, stamp *fileStamp) (*managedOutput, error) {
	if stamp == nil {
		return nil, nil
	}
	current, err := currentOutput(destination, target)
	if err != nil {
		return nil, err
	}
	if current == nil || current.Hash != old.Output.Hash {
		return nil, fmt.Errorf("owned destination %q has changed outside mobile-media", target)
	}
	return current, nil
}

func applyExportChange(ctx context.Context, parent *os.Root, state string, archive archiveIdentity, change exportChange) error {
	source, destination := archive.Source, archive.Destination
	pending := exportTransaction{Target: change.target, Before: change.before}
	var staged string
	if change.desired != nil {
		work, err := os.MkdirTemp(state, ".render-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(work)
		staged = filepath.Join(work, "media"+filepath.Ext(change.target))
		pending.After, err = prepareExportOutput(ctx, archive, staged, change.desired, change.reuse)
		if err != nil {
			return err
		}
	}

	current, err := currentOutput(destination, change.target)
	if err != nil {
		return err
	}
	if current == nil && pending.Before != nil ||
		current != nil && (pending.Before == nil || *current != *pending.Before) {
		return errors.New("destination changed since planning")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	actual, err := identifyArchive(source, destination)
	if err != nil {
		return err
	}
	if actual != archive {
		return errors.New("export source or destination changed during export")
	}
	if change.deletedSource != "" {
		if _, err := os.Lstat(filepath.Join(source, change.deletedSource)); !errors.Is(err, fs.ErrNotExist) {
			if err != nil {
				return err
			}
			return fmt.Errorf("deleted source %q reappeared during export", change.deletedSource)
		}
	}
	if err := writeStateJSON(pendingPath(state), pending); err != nil {
		return err
	}
	target := filepath.Join(filepath.Base(destination), change.target)
	if staged == "" {
		if current != nil {
			if err := parent.Remove(target); err != nil {
				return err
			}
		}
	} else {
		if err := parent.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		relativeStage := filepath.Join(filepath.Base(state), filepath.Base(filepath.Dir(staged)), filepath.Base(staged))
		if current == nil {
			if err := parent.Link(relativeStage, target); err != nil {
				return err
			}
		} else if err := parent.Rename(relativeStage, target); err != nil {
			return err
		}
	}
	if staged != "" || current != nil {
		if err := syncDirectory(filepath.Dir(filepath.Join(destination, change.target))); err != nil {
			return err
		}
	}
	return finishExportTransaction(state, pending)
}

func prepareExportOutput(ctx context.Context, archive archiveIdentity, staged string, item *desiredExport, reuse *managedExport) (*managedExport, error) {
	source, destination := archive.Source, archive.Destination
	if reuse == nil {
		if err := renderExport(ctx, filepath.Join(source, item.source), staged, item.exportEntry); err != nil {
			return nil, err
		}
	} else {
		reused, err := currentOutput(destination, reuse.Target)
		if err != nil {
			return nil, err
		}
		if reused == nil || reused.Hash != reuse.Output.Hash {
			return nil, fmt.Errorf("reusable export %q changed", reuse.Target)
		}
		if err := copyMedia(filepath.Join(destination, reuse.Target), staged); err != nil {
			return nil, err
		}
		copied, err := fingerprint(staged)
		if err != nil {
			return nil, err
		}
		if copied.Hash != reused.Hash {
			return nil, fmt.Errorf("reusable export %q changed during copying", reuse.Target)
		}
		if item.record.Metadata != reuse.Metadata {
			if err := embedCatalogMetadata(ctx, staged, item.exportEntry); err != nil {
				return nil, err
			}
		}
	}
	input, err := readExportInputs(source, item.exportEntry)
	if err != nil {
		return nil, err
	}
	if input != item.record {
		return nil, errors.New("source media changed during export")
	}
	if err := syncOutput(staged); err != nil {
		return nil, err
	}
	input.Output, err = fingerprint(staged)
	if err != nil {
		return nil, err
	}
	return &input, nil
}

func syncOutput(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return file.Sync()
}
