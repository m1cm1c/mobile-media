package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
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
	writeSidecar := func(name string, fields ...string) {
		t.Helper()
		path := filepath.Join(source, name+".xmp")
		args := []string{"-config", "", "-overwrite_original", "-XMP-photoshop:DateCreated=2020:02:03 04:05:06+01:00"}
		args = append(args, fields...)
		if err := runMediaTool(ctx, "", exifToolCommand, append(args, path)...); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"one.jpg", "two.jpg"} {
		if err := os.WriteFile(filepath.Join(source, name), jpegBytes.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		writeSidecar(name, "-XMP-dc:Subject=Original tag", "-XMP-dc:Description=Original caption")
	}
	invoke := func(mode string) (string, error) {
		t.Helper()
		var out, progress bytes.Buffer
		err := run(ctx, []string{mode, "--source", source, "--destination", destination}, &out, &progress)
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
	path := filepath.Join(destination, "one.jpg")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	sidecarPath := filepath.Join(source, "one.jpg.xmp")
	sidecar, err := os.ReadFile(sidecarPath)
	if err != nil {
		t.Fatal(err)
	}
	reordered := bytes.Replace(sidecar,
		[]byte("rdf:about=''\n  xmlns:dc='http://purl.org/dc/elements/1.1/'"),
		[]byte("xmlns:dc='http://purl.org/dc/elements/1.1/'\n  rdf:about=''"), 1)
	if bytes.Equal(sidecar, reordered) {
		t.Fatal("could not reorder sidecar attributes")
	}
	if err := os.WriteFile(sidecarPath, reordered, 0600); err != nil {
		t.Fatal(err)
	}
	check("--dry-run", "Changes: 0 | Unchanged: 2")
	check("--export", "Changes: 0 | Unchanged: 2")
	afterReorder, err := os.Stat(path)
	if err != nil || stamp(before) != stamp(afterReorder) {
		t.Fatalf("attribute reordering changed the destination: %v", err)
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
	writeSidecar("one.jpg", "-XMP-dc:Subject=Revised tag", "-XMP-dc:Description=")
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
	if err != nil || strings.Contains(string(tags), "Original") || !strings.Contains(string(tags), "Revised tag") {
		t.Fatalf("sidecar changes were not applied to XMP and IPTC: %s %v", tags, err)
	}

	unrelated := filepath.Join(destination, "unrelated.dat")
	if err := os.WriteFile(unrelated, []byte("keep me"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", ".xmp"} {
		if err := os.Rename(filepath.Join(source, "two.jpg"+suffix), filepath.Join(source, "renamed.jpg"+suffix)); err != nil {
			t.Fatal(err)
		}
	}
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
	var files []mediaFile
	for _, file := range []mediaFile{
		{path: sourceFile, kind: photo, format: "JPEG"},
		{path: sourceFile + ".xmp", format: "XMP", dates: []dateCandidate{{"XMP capture", "2020-02-03"}}},
	} {
		if err := os.WriteFile(file.path, []byte("<fixture/>"), 0600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(file.path)
		if err != nil {
			t.Fatal(err)
		}
		file.bytes, file.modified = info.Size(), info.ModTime()
		files = append(files, file)
	}
	err = runIncremental(context.Background(), &bytes.Buffer{}, source, destination, files, files[0].modified, false, false)
	if err == nil || !strings.Contains(err.Error(), "large prune") {
		t.Fatalf("large prune did not stop the export: %v", err)
	}
	outputs, err := os.ReadDir(destination)
	if err != nil || len(outputs) != largePruneMinFiles {
		t.Fatalf("large prune modified the destination: %v %v", outputs, err)
	}
}
