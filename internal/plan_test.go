package internal

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBuildExportPlan(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	files := []mediaFile{
		{path: filepath.Join(root, "original.mp4"), kind: video, format: "MP4", codec: "h264"},
		{path: filepath.Join(root, "photo.heic"), kind: photo, format: "HEIC"},
		{path: filepath.Join(root, "photo.jpg"), kind: photo, format: "JPEG"},
		{path: filepath.Join(root, "clip.mov"), kind: video, format: "MOV", codec: "h264", bytes: largeVideoBytes + 1},
		{path: filepath.Join(root, "missing.jpg"), kind: photo, format: "JPEG", modified: now,
			dates: []dateCandidate{{"EXIF capture", "2024-01-03"}}},
		{path: filepath.Join(root, "undated.jpg"), kind: photo, format: "JPEG", modified: now},
		{path: filepath.Join(root, "undated.mov"), kind: video, format: "MOV", codec: "h264", bytes: largeVideoBytes + 1, modified: now},
	}
	catalog := map[string]catalogMetadata{
		filepath.Join(root, "original.mp4"): {Date: "2026-12-01"},
		filepath.Join(root, "photo.heic"):   {Date: "2024-01-03"},
		filepath.Join(root, "photo.jpg"):    {Date: "2026-12-01"},
		filepath.Join(root, "clip.mov"):     {Date: "2026-12-01"},
		filepath.Join(root, "undated.jpg"):  {},
		filepath.Join(root, "undated.mov"):  {},
	}
	plan, err := buildExportPlan(root, files, catalog, now)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		action exportAction
		target string
		reason string
	}{
		{reducePhoto, "photo.heic.jpg", ""},
		{copyOriginal, "photo.jpg", ""},
		{blocked, "", "missing from digiKam catalog"},
		{blocked, "", "digiKam catalog has no usable capture date"},
		{copyOriginal, "original.mp4", ""},
		{reduceVideo, "clip.mp4", ""},
		{blocked, "", "digiKam catalog has no usable capture date"},
	}
	if len(plan) != len(want) {
		t.Fatalf("plan contains %d entries, want %d", len(plan), len(want))
	}
	for i, expected := range want {
		if got := plan[i]; got.action != expected.action || got.target != expected.target || got.reason != expected.reason {
			t.Errorf("entry %d = %+v, want %+v", i, got, expected)
		}
	}
}

func TestDryRunCommand(t *testing.T) {
	for _, tool := range []string{exifToolCommand, ffprobeCommand} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("fixture requires %s: %v", tool, err)
		}
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	canonicalHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	sourceDefault := "fixtures/collection"
	destinationDefault := "fixtures/archive"
	root := filepath.Join(canonicalHome, sourceDefault)
	destination := filepath.Join(canonicalHome, destinationDefault)
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(destination, 0700); err != nil {
		t.Fatal(err)
	}
	var pixels bytes.Buffer
	if err := jpeg.Encode(&pixels, image.NewRGBA(image.Rect(0, 0, 16, 8)), nil); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"album", ".dtrash"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"album/altes Foto.jpg", "uncataloged.jpg", ".dtrash/trash.jpg"} {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, pixels.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
	}
	database := catalogFixture(t, root)
	catalogSQL(t, database, `
INSERT INTO Images VALUES (1, 2, 'altes Foto.jpg', 1, 1), (2, 1, 'uncataloged.jpg', 3, 1);
INSERT INTO ImageInformation VALUES (1, '2020-02-03T04:05:06', NULL);
`)
	if err := os.Rename(database, filepath.Join(root, digikamDBName)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "uncataloged.jpg.xmp"), []byte("ignored XMP"), 0600); err != nil {
		t.Fatal(err)
	}
	var out, progress bytes.Buffer
	if err := runWithArchiveDefaults(context.Background(), []string{"--dry-run"}, &out, &progress, sourceDefault, destinationDefault); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"Source: " + root + "\n",
		"Destination: " + destination + "\n",
		`JPEG "album/altes Foto.jpg" -> "album/altes Foto.jpg"`,
		`BLOCKED "uncataloged.jpg": missing from digiKam catalog`,
		"Copy: 0 | JPEG: 1 | Video: 0 | Blocked: 1",
	} {
		if !strings.Contains(out.String(), expected) {
			t.Errorf("missing %q in preview:\n%s", expected, out.String())
		}
	}
	if entries, err := os.ReadDir(destination); err != nil || len(entries) != 0 {
		t.Fatalf("destination changed: entries=%v error=%v", entries, err)
	}
}

func TestDryRunDestinationSafety(t *testing.T) {
	root, destination := t.TempDir(), t.TempDir()
	if _, err := planDestination(root, filepath.Join(root, "overlap")); err == nil {
		t.Fatal("accepted a destination under the source")
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(destination, "album")); err != nil {
		t.Fatal(err)
	}
	if reason, err := destinationConflict(destination, "album/photo.jpg"); err != nil || reason == "" {
		t.Fatalf("destination symlink parent: reason=%q err=%v", reason, err)
	}
	existing := filepath.Join(destination, "existing.jpg")
	if err := os.WriteFile(existing, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if reason, err := destinationConflict(destination, "existing.jpg"); err != nil || reason != "destination already exists" {
		t.Fatalf("existing destination: reason=%q err=%v", reason, err)
	}
}
