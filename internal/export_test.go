package internal

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAACRecoveryRejectsOtherErrors(t *testing.T) {
	const probe = "[aac @ 0x4] channel element 2.1 is not allocated"
	const duplicate = "[aac @ 0x6] channel element 0.0 duplicate"
	const other = "[hevc @ 0x5] Error parsing NAL unit"
	const decoderError = "[aist#0:1/aac @ 0x2] [dec:aac @ 0x3] Error submitting packet to decoder: Invalid data found when processing input"
	const muxerError = "[out#0/mp4 @ 0x5] Error writing trailer: No space left on device"
	const diagnostics = probe + "\n" + decoderError
	const reportedDiagnostics = "[aac @ 0x55aa39e29080] channel element 0.0 duplicate\n" +
		"[aist#0:1/aac @ 0x55aa39b72d40] [dec:aac @ 0x55aa39e28900] Error submitting packet to decoder: Invalid data found when processing input\n" +
		"[aist#0:1/aac @ 0x55aa39b72d40] [dec:aac @ 0x55aa39e28900] Error processing packet in decoder: Invalid data found when processing input\n" +
		"[aist#0:1/aac @ 0x55aa39b72d40] [dec:aac @ 0x55aa39e28900] Task finished with error code: -1094995529 (Invalid data found when processing input)\n" +
		"[aist#0:1/aac @ 0x55aa39b72d40] [dec:aac @ 0x55aa39e28900] Terminating thread with return code -1094995529 (Invalid data found when processing input)\n" +
		"[aost#0:1/aac @ 0x55aa39e22b00] [enc:aac @ 0x55aa39e38ac0] Could not open encoder before EOF\n" +
		"[aost#0:1/aac @ 0x55aa39e22b00] Task finished with error code: -22 (Invalid argument)\n" +
		"[aost#0:1/aac @ 0x55aa39e22b00] Terminating thread with return code -22 (Invalid argument)\n" +
		"[out#0/mp4 @ 0x55aa39e1c080] Nothing was written into output file, because at least one of its streams received no packets."

	for _, tt := range []struct {
		name   string
		match  bool
		stderr string
	}{
		{"standalone probe", false, probe},
		{"decoder error without channel diagnostic", false, decoderError},
		{"other error before diagnostics", false, other + "\n" + diagnostics},
		{"other error after diagnostics", false, diagnostics + "\n" + other},
		{"other error after decoder diagnostic", false, diagnostics + "\n[aist#0:1/aac @ 0x2] [dec:aac @ 0x3] Error processing packet in decoder: Invalid data found when processing input\n" + other},
		{"unrelated AAC decoder error", false, diagnostics + "\n[aist#0:1/aac @ 0x2] [dec:aac @ 0x3] Error processing packet in decoder: Cannot allocate memory"},
		{"unrelated AAC encoder error", false, diagnostics + "\n[aost#0:1/aac @ 0x4] Task finished with error code: -12 (Cannot allocate memory)"},
		{"unrelated MP4 muxer error", false, diagnostics + "\n" + muxerError},
		{"unrelated error on channel diagnostic line", false, probe + " " + muxerError + "\n" + decoderError},
		{"standalone duplicate", false, duplicate},
		{"duplicate with decoder error", true, duplicate + "\n" + decoderError},
		{"channel and decoder errors on one line", true, probe + " " + decoderError},
		{"reported diagnostics", true, reportedDiagnostics},
	} {
		if matched := recoverableAACDiagnostics.MatchString(tt.stderr); matched != tt.match {
			t.Errorf("%s: expected match=%v, got match=%v for %q", tt.name, tt.match, matched, tt.stderr)
		}
	}
}

func TestEncodeVideoRecoversAACChannelError(t *testing.T) {
	for _, tool := range []string{ffmpegCommand, ffprobeCommand} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("AAC recovery requires %s: %v", tool, err)
		}
	}
	ctx := context.Background()
	source := filepath.Join(t.TempDir(), "source.mp4")
	if err := runMediaTool(ctx, "", ffmpegCommand, "-nostdin", "-v", "error",
		"-f", "lavfi", "-i", "color=size=64x64:duration=1", "-f", "lavfi", "-i", "sine=sample_rate=48000:duration=1",
		"-c:v", "mpeg4", "-c:a", "aac", source); err != nil {
		t.Fatal(err)
	}
	positions, err := exec.CommandContext(ctx, ffprobeCommand, "-v", "error", "-select_streams", "a:0",
		"-show_entries", "packet=pos", "-of", "default=nw=1:nk=1", source).Output()
	if err != nil {
		t.Fatal(err)
	}
	packets := strings.Fields(string(positions))
	if len(packets) < 16 {
		t.Fatalf("expected at least 16 AAC packets, got %d", len(packets))
	}
	input, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name    string
		packets []int
	}{
		{"first packet", []int{0}},
		{"later packet", []int{15}},
		{"two packets", []int{0, 15}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			corrupt := bytes.Clone(input)
			for _, packet := range tt.packets {
				position, err := strconv.Atoi(packets[packet])
				if err != nil || position < 0 || position >= len(input) {
					t.Fatalf("could not locate AAC packet: position=%d, error=%v", position, err)
				}
				corrupt[position] = 0x42 // Mark this packet as starting with coupling channel element 2.1.
			}
			dir := t.TempDir()
			source := filepath.Join(dir, "source.mp4")
			if err := os.WriteFile(source, corrupt, 0600); err != nil {
				t.Fatal(err)
			}
			var progress bytes.Buffer
			output := filepath.Join(dir, "media.mp4")
			if err := encodeVideo(ctx, &progress, source, output, 64); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(progress.String(), "skipping unreadable AAC audio") {
				t.Fatalf("missing AAC recovery warning: %s", progress.String())
			}
			if err := runMediaTool(ctx, "", ffmpegCommand, "-nostdin", "-v", "error", "-xerror",
				"-i", output, "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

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
