package internal

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestIncrementalExport(t *testing.T) {
	for _, tool := range []string{exifToolCommand, ffprobeCommand, magickCommand} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("incremental export requires %s: %v", tool, err)
		}
	}
	ctx := context.Background()
	source := t.TempDir()
	destination := filepath.Join(t.TempDir(), "mobile")
	var jpegBytes bytes.Buffer
	if err := jpeg.Encode(&jpegBytes, image.NewRGBA(image.Rect(0, 0, 64, 32)), nil); err != nil {
		t.Fatal(err)
	}
	database := catalogFixture(t, source)
	catalogSQL(t, database, `
INSERT INTO Images VALUES (1, 1, 'one.jpg', 1, 1), (2, 1, 'two.jpg', 1, 1);
INSERT INTO ImageInformation SELECT id, '2020-02-03T04:05:06', NULL FROM Images;
INSERT INTO Tags VALUES (1, 0, 'Original tag'), (2, 0, 'Revised tag'), (3, 0, 'Second tag');
INSERT INTO ImageTags SELECT id, 1 FROM Images;
INSERT INTO ImageComments (imageid, type, language, comment) SELECT id, 1, 'x-default', 'Original caption' FROM Images;
INSERT INTO ImagePositions VALUES (1, NULL, NULL, 28);
`)
	for _, name := range []string{"one.jpg", "two.jpg"} {
		if err := os.WriteFile(filepath.Join(source, name), jpegBytes.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var progress bytes.Buffer
	invoke := func(mode string) (string, error) {
		t.Helper()
		var out bytes.Buffer
		progress.Reset()
		err := Run(ctx, []string{mode, "--digikam-db", database, "--source", source, "--destination", destination}, &out, &progress)
		return out.String(), err
	}
	check := func(mode, expected string) {
		t.Helper()
		output, err := invoke(mode)
		if err != nil || !strings.Contains(output, expected) {
			t.Fatalf("%s wanted %q: output=%s error=%v", mode, expected, output, err)
		}
	}
	check("--export", "Changes: 2 | Unchanged: 0")
	if !strings.Contains(progress.String(), `Starting JPEG "one.jpg"`) {
		t.Fatalf("missing per-file export progress: %s", progress.String())
	}
	path := filepath.Join(destination, "one.jpg")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	check("--dry-run", "Changes: 0 | Unchanged: 2")
	check("--export", "Changes: 0 | Unchanged: 2")
	unchanged, err := os.Stat(path)
	if err != nil || stamp(before) != stamp(unchanged) {
		t.Fatalf("unchanged catalog metadata changed the destination: %v", err)
	}

	state := exportStatePath(destination)
	var record managedExport
	if err := readStateJSON(recordPath(state, "one.jpg"), &record); err != nil {
		t.Fatal(err)
	}
	record.Metadata = strings.TrimPrefix(record.Metadata, "altitude-v1:")
	if err := writeStateJSON(recordPath(state, "one.jpg"), record); err != nil {
		t.Fatal(err)
	}
	check("--dry-run", `METADATA "one.jpg"`)
	record.Metadata = ""
	if err := writeStateJSON(recordPath(state, "one.jpg"), struct {
		managedExport
		Sidecar string
	}{record, "old-xmp-digest"}); err != nil {
		t.Fatal(err)
	}

	hashImage := func() string {
		t.Helper()
		value, err := exec.CommandContext(ctx, exifToolCommand, "-config", "", "-api", "RequestAll=3", "-s3", "-ImageDataHash", path).Output()
		if err != nil || len(value) == 0 {
			t.Fatalf("read image hash: %s %v", value, err)
		}
		return string(value)
	}
	encoded := hashImage()
	check("--dry-run", `METADATA "one.jpg"`)
	catalogSQL(t, database, `
UPDATE ImageTags SET tagid = 2 WHERE imageid = 1;
INSERT INTO ImageTags VALUES (1, 3);
DELETE FROM ImageComments WHERE imageid = 1;
`)
	check("--dry-run", `METADATA "one.jpg"`)
	stillBefore, err := os.Stat(path)
	if err != nil || !os.SameFile(before, stillBefore) {
		t.Fatalf("dry run wrote the destination: %v", err)
	}
	check("--export", `METADATA "one.jpg"`)
	if hashImage() != encoded {
		t.Fatal("metadata update recompressed the JPEG")
	}
	tags, err := exec.CommandContext(ctx, exifToolCommand, "-config", "", "-s3", "-Subject", "-Keywords", "-Description", "-Caption-Abstract", path).Output()
	if err != nil || strings.Contains(string(tags), "Original") || strings.Count(string(tags), "Revised tag") != 2 || strings.Count(string(tags), "Second tag") != 2 {
		t.Fatalf("catalog changes were not applied to XMP and IPTC: %s %v", tags, err)
	}

	unrelated := filepath.Join(destination, "unrelated.dat")
	if err := os.WriteFile(unrelated, []byte("keep me"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(source, "two.jpg"), filepath.Join(source, "renamed.jpg")); err != nil {
		t.Fatal(err)
	}
	catalogSQL(t, database, "UPDATE Images SET name = 'renamed.jpg' WHERE id = 2")
	check("--export", `RELOCATE "renamed.jpg"`)
	if _, err := os.Stat(filepath.Join(destination, "two.jpg")); !os.IsNotExist(err) {
		t.Fatalf("stale export was not removed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(destination, "renamed.jpg"), []byte("external edit"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(source, "renamed.jpg")); err != nil {
		t.Fatal(err)
	}
	if _, err := invoke("--export"); err == nil || !strings.Contains(err.Error(), "changed outside mobile-media") {
		t.Fatalf("refused to remove a changed file: %v", err)
	}
	for _, file := range []string{unrelated, filepath.Join(destination, "renamed.jpg")} {
		if _, err := os.Stat(file); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(source, "one.jpg")); err != nil {
		t.Fatal(err)
	}
	if _, err := invoke("--export"); err == nil || !strings.Contains(err.Error(), "source contains no exportable media") {
		t.Fatalf("empty source was not rejected: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("empty source damaged the archive: %v", err)
	}
}

func TestRecoverPublishedExport(t *testing.T) {
	source := t.TempDir()
	destination := filepath.Join(t.TempDir(), "mobile")
	state := exportStatePath(destination)
	lock, err := openIncrementalArchive(state, source, destination, false)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	target := filepath.Join(destination, "sample.jpg")
	if err := os.WriteFile(target, []byte("published sample"), 0600); err != nil {
		t.Fatal(err)
	}
	fingerprint, err := fingerprint(target)
	if err != nil {
		t.Fatal(err)
	}
	record := managedExport{Source: "sample.jpg", Target: "sample.jpg", Output: fingerprint}
	pending := exportTransaction{Target: record.Target, After: &record}
	if err := writeStateJSON(pendingPath(state), pending); err != nil {
		t.Fatal(err)
	}
	if err := recoverExportTransaction(state, destination, false); err != nil {
		t.Fatal(err)
	}
	records, err := loadRecords(state)
	if err != nil || records[record.Target] != record {
		t.Fatalf("published output was not recovered: %v %v", records, err)
	}
	if _, err := os.Stat(pendingPath(state)); !os.IsNotExist(err) {
		t.Fatalf("pending transaction survived recovery: %v", err)
	}
}

func TestLargePruneNeedsApproval(t *testing.T) {
	source := t.TempDir()
	destination := filepath.Join(t.TempDir(), "mobile")
	state := exportStatePath(destination)
	lock, err := openIncrementalArchive(state, source, destination, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < largePruneMinFiles; i++ {
		name := fmt.Sprintf("removed-%d.jpg", i)
		path := filepath.Join(destination, name)
		if err := os.WriteFile(path, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		output, err := fingerprint(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeStateJSON(recordPath(state, name), managedExport{Source: name, Target: name, Output: output}); err != nil {
			t.Fatal(err)
		}
	}
	sourceFile := filepath.Join(source, "retained.jpg")
	if err := os.WriteFile(sourceFile, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(sourceFile)
	if err != nil {
		t.Fatal(err)
	}
	files := []mediaFile{{path: sourceFile, kind: photo, format: "JPEG", bytes: info.Size(), modified: info.ModTime()}}
	catalog := map[string]catalogMetadata{sourceFile: {Date: "2020-02-03"}}
	err = runIncremental(context.Background(), &bytes.Buffer{}, io.Discard, source, destination, files, catalog, info.ModTime(), false, false)
	if err == nil || !strings.Contains(err.Error(), "large prune") {
		t.Fatalf("large prune did not stop the export: %v", err)
	}
	outputs, err := os.ReadDir(destination)
	if err != nil || len(outputs) != largePruneMinFiles {
		t.Fatalf("large prune modified the destination: %v %v", outputs, err)
	}
}
