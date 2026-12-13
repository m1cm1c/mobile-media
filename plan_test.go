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
	"time"
)

func TestBuildExportPlan(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	files := []mediaFile{
		{path: filepath.Join(root, "original.mp4"), kind: video, format: "MP4", codec: "h264"},
		{path: filepath.Join(root, "original.mp4.xmp"), format: "XMP", dates: []dateCandidate{{"XMP capture", "2026-12-01"}}},
		{path: filepath.Join(root, "photo.heic"), kind: photo, format: "HEIC"},
		{path: filepath.Join(root, "photo.heic.xmp"), format: "XMP", dates: []dateCandidate{{"XMP capture", "2024-01-03"}}},
		{path: filepath.Join(root, "photo.jpg"), kind: photo, format: "JPEG"},
		{path: filepath.Join(root, "photo.jpg.xmp"), format: "XMP", dates: []dateCandidate{{"XMP capture", "2026-12-01"}}},
		{path: filepath.Join(root, "clip.mov"), kind: video, format: "MOV", codec: "h264", bytes: largeVideoBytes + 1},
		{path: filepath.Join(root, "clip.mov.xmp"), format: "XMP", dates: []dateCandidate{{"XMP capture", "2026-12-01"}}},
		{path: filepath.Join(root, "missing.jpg"), kind: photo, format: "JPEG", modified: now,
			dates: []dateCandidate{{"EXIF capture", "2024-01-03"}}},
		{path: filepath.Join(root, "undated.jpg"), kind: photo, format: "JPEG", modified: now},
		{path: filepath.Join(root, "undated.jpg.xmp"), format: "XMP", dates: []dateCandidate{{"Embedded creation", "2024-01-03"}}},
	}
	plan, err := buildExportPlan(root, files, now)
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
		{blocked, "", "missing filename.ext.xmp sidecar"},
		{blocked, "", "sidecar has no usable capture date"},
		{copyOriginal, "original.mp4", ""},
		{reduceVideo, "clip.mp4", ""},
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
	root, destination := t.TempDir(), t.TempDir()
	var pixels bytes.Buffer
	if err := jpeg.Encode(&pixels, image.NewRGBA(image.Rect(0, 0, 16, 8)), nil); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"album", ".dtrash"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"album/altes Foto.jpg", "without-sidecar.jpg", ".dtrash/trash.jpg"} {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, pixels.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		if name == "without-sidecar.jpg" {
			continue
		}
		xmp := fmt.Sprintf(`<x:xmpmeta xmlns:x="adobe:ns:meta/">
 <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
  <rdf:Description xmlns:photoshop="http://ns.adobe.com/photoshop/1.0/" photoshop:DateCreated="%s"/>
 </rdf:RDF>
</x:xmpmeta>`, time.Now().AddDate(-2, 0, 0).Format(time.RFC3339))
		if err := os.WriteFile(path+".xmp", []byte(xmp), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out, progress bytes.Buffer
	if err := run(context.Background(), []string{"--dry-run", "--source", root, "--destination", destination}, &out, &progress); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		`JPEG "album/altes Foto.jpg" -> "album/altes Foto.jpg"`,
		`BLOCKED "without-sidecar.jpg": missing filename.ext.xmp sidecar`,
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
