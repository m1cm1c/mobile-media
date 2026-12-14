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

	database := catalogFixture(t, source)
	catalogSQL(t, database, `
INSERT INTO Images VALUES (1, 1, 'old.jpg', 1, 1), (2, 1, 'recent.jpg', 1, 1), (3, 1, 'portrait.mp4', 1, 2);
INSERT INTO Tags VALUES (1, 0, 'Category'), (2, 1, 'Mobile test'), (3, 0, 'Internal');
INSERT INTO TagProperties VALUES (3, 'internalTag');
INSERT INTO ImageTags SELECT id, 2 FROM Images UNION ALL SELECT id, 3 FROM Images;
INSERT INTO ImageInformation SELECT id, '2020-02-03T04:05:06', 4 FROM Images;
UPDATE ImageInformation SET creationDate = '`+time.Now().AddDate(0, -1, 0).Format("2006-01-02T15:04:05")+`' WHERE imageid = 2;
INSERT INTO ImageComments (imageid, type, language, comment) SELECT id, 1, 'x-default', 'Test caption' FROM Images;
INSERT INTO ImageComments (imageid, type, language, comment) SELECT id, 3, 'x-default', 'Test title' FROM Images;
INSERT INTO ImagePositions SELECT id, -12.25, -47.5, -4 FROM Images;
`)
	var out, progress bytes.Buffer
	args := []string{"--sample-export", "--digikam-db", database, "--source", source, "--destination", destination}
	if err := Run(ctx, args, &out, &progress); err != nil {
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
			"-Subject", "-HierarchicalSubject", "-TagsList", "-Title", "-Description", "-Rating", "-DateTimeOriginal", "-CreationDate", "-GPSLatitude", "-GPSLongitude",
			"-GPSLatitudeRef", "-GPSLongitudeRef", "-GPSCoordinates", "-GPSAltitude", "-GPSAltitudeRef", path).Output()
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
			"XMP-lr:HierarchicalSubject": "Category|Mobile test", "XMP-digiKam:TagsList": "Category/Mobile test",
			"XMP-exif:GPSAltitude": "4", "XMP-exif:GPSAltitudeRef": "1",
			"XMP-exif:GPSLatitude": "-12.25", "XMP-exif:GPSLongitude": "-47.5",
		} {
			value := tags.value(key)
			if key == "XMP-dc:Subject" || key == "XMP-lr:HierarchicalSubject" || key == "XMP-digiKam:TagsList" {
				value = strings.Trim(value, `[]" `)
			}
			if value != expected {
				t.Errorf("%s %s = %q, want %q", name, key, value, expected)
			}
		}
		if name == "portrait.mp4" {
			if tags.value("Keys:CreationDate") == "" || tags.value("Keys:GPSCoordinates") != "-12.25 -47.5" || tags.value("Keys:Title") != "Test title" || tags.value("Keys:Description") != "Test caption" {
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
	if err := Run(ctx, args, &out, &progress); err == nil || !strings.Contains(err.Error(), "destination already exists") {
		t.Fatalf("retry should refuse an existing destination file: %v", err)
	}
	altitude := -12.5
	for _, entry := range []exportEntry{
		{target: "recent.jpg", kind: photo, action: copyOriginal},
		{target: "portrait.mp4", kind: video, action: reduceVideo},
	} {
		entry.date = time.Now()
		entry.metadata.Altitude = &altitude
		path := filepath.Join(destination, entry.target)
		if err := embedCatalogMetadata(ctx, path, entry); err != nil {
			t.Fatal(err)
		}
		output, err := exec.CommandContext(ctx, exifToolCommand, "-config", "", "-j", "-n", "-G1", "-a",
			"-GPSAltitude", "-GPSAltitudeRef", "-GPSLatitude", "-GPSLongitude", "-GPSCoordinates", path).Output()
		if err != nil {
			t.Fatal(err)
		}
		rows, err := decodeMetadataRows(output)
		if err != nil {
			t.Fatal(err)
		}
		tags := rows[path]
		if tags.value("XMP-exif:GPSAltitude") != "12.5" || tags.value("XMP-exif:GPSAltitudeRef") != "1" ||
			tags.value("XMP-exif:GPSLatitude") != "" || tags.value("XMP-exif:GPSLongitude") != "" || tags.value("Keys:GPSCoordinates") != "" {
			t.Errorf("%s did not retain altitude independently: %s", entry.target, output)
		}
		if entry.kind == photo && (tags.value("GPS:GPSAltitude") != "12.5" || tags.value("GPS:GPSAltitudeRef") != "1" ||
			tags.value("GPS:GPSLatitude") != "" || tags.value("GPS:GPSLongitude") != "") {
			t.Errorf("JPEG did not retain EXIF altitude independently: %s", output)
		}
	}
}
