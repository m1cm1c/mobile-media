package main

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

func TestSampleExport(t *testing.T) {
	for _, tool := range []string{exifToolCommand, ffprobeCommand, magickCommand, ffmpegCommand} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("sample export requires %s: %v", tool, err)
		}
	}
	ctx := context.Background()
	source := t.TempDir()
	destination := filepath.Join(t.TempDir(), "sample")
	var original bytes.Buffer
	if err := jpeg.Encode(&original, image.NewRGBA(image.Rect(0, 0, 64, 32)), nil); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"old.jpg", "recent.jpg"} {
		if err := os.WriteFile(filepath.Join(source, name), original.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
	}
	videoSource := filepath.Join(source, "portrait.mp4")
	if err := runMediaTool(ctx, "", ffmpegCommand, "-nostdin", "-v", "error", "-f", "lavfi", "-i",
		"color=size=48x96:rate=25:duration=1", "-c:v", "mpeg4", "-threads", "1", videoSource); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"old.jpg", "recent.jpg", "portrait.mp4"} {
		date := "2020:02:03 04:05:06+01:00"
		if name == "recent.jpg" {
			date = time.Now().AddDate(0, -1, 0).Format("2006:01:02 15:04:05-07:00")
		}
		if err := runMediaTool(ctx, "", exifToolCommand, "-config", "",
			"-XMP-photoshop:DateCreated="+date, "-XMP-dc:Subject=Mobile test", "-XMP-dc:Title=Test title",
			"-XMP-dc:Description=Test caption", "-XMP-xmp:Rating=4",
			"-XMP-exif:GPSLatitude=-12.25", "-XMP-exif:GPSLongitude=-47.5",
			filepath.Join(source, name+".xmp")); err != nil {
			t.Fatal(err)
		}
	}

	var out, progress bytes.Buffer
	args := []string{"--sample-export", "--source", source, "--destination", destination}
	if err := run(ctx, args, &out, &progress); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{`JPEG "old.jpg"`, `COPY "recent.jpg"`, `VIDEO "portrait.mp4"`} {
		if !strings.Contains(out.String(), expected) {
			t.Fatalf("sample export missing %q in %s", expected, out.String())
		}
	}
	for _, name := range []string{"old.jpg", "recent.jpg", "portrait.mp4"} {
		path := filepath.Join(destination, name)
		output, err := exec.CommandContext(ctx, exifToolCommand, "-config", "", "-j", "-n", "-G1", "-a",
			"-Subject", "-Title", "-Description", "-Rating", "-DateTimeOriginal", "-CreationDate", "-GPSLatitude", "-GPSLongitude",
			"-GPSLatitudeRef", "-GPSLongitudeRef", "-GPSCoordinates", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		rows, err := decodeMetadataRows(output)
		if err != nil {
			t.Fatal(err)
		}
		tags := rows[path]
		for key, expected := range map[string]string{
			"XMP-dc:Subject": "Mobile test", "XMP-dc:Title": "Test title",
			"XMP-dc:Description": "Test caption", "XMP-xmp:Rating": "4",
			"XMP-exif:GPSLatitude": "-12.25", "XMP-exif:GPSLongitude": "-47.5",
		} {
			value := tags.value(key)
			if key == "XMP-dc:Subject" {
				value = strings.Trim(value, `[]" `)
			}
			if value != expected {
				t.Errorf("%s %s = %q, want %q", name, key, value, expected)
			}
		}
		if name == "portrait.mp4" {
			if tags.value("Keys:CreationDate") == "" || tags.value("Keys:GPSCoordinates") != "-12.25 -47.5" {
				t.Errorf("video is missing native date or GPS: %s", output)
			}
		} else if tags.value("ExifIFD:DateTimeOriginal") == "" || tags.value("GPS:GPSLatitudeRef") != "S" || tags.value("GPS:GPSLongitudeRef") != "W" {
			t.Errorf("JPEG is missing EXIF date or GPS references: %s", output)
		}
	}
	portrait := mediaFile{path: filepath.Join(destination, "portrait.mp4"), kind: video}
	readVideo(ctx, &portrait)
	if portrait.codec != "hevc" || portrait.width != 48 || portrait.height != 96 {
		t.Errorf("unexpected portrait video output: %+v", portrait)
	}
	recentSource := filepath.Join(source, "recent.jpg")
	recentOutput := filepath.Join(destination, "recent.jpg")
	imageHash := func(path string) string {
		t.Helper()
		hash, err := exec.CommandContext(ctx, exifToolCommand, "-config", "", "-api", "RequestAll=3", "-s3", "-ImageDataHash", path).Output()
		if err != nil || len(hash) == 0 {
			t.Fatalf("hash JPEG image data: %s %v", hash, err)
		}
		return string(hash)
	}
	if imageHash(recentSource) != imageHash(recentOutput) {
		t.Error("recent export changed the JPEG image data")
	}
	if contents, err := os.ReadFile(recentSource); err != nil || !bytes.Equal(contents, original.Bytes()) {
		t.Fatalf("original photo changed: %v", err)
	}
	if err := run(ctx, args, &out, &progress); err == nil || !strings.Contains(err.Error(), "destination already exists") {
		t.Fatalf("retry should refuse an existing destination file: %v", err)
	}
}
