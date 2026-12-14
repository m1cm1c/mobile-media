package internal

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCaptureDateAndCutoff(t *testing.T) {
	now := time.Date(2024, time.August, 31, 12, 0, 0, 0, time.UTC)
	want := time.Date(2024, time.February, 29, 12, 0, 0, 0, time.UTC)
	if got := retentionCutoff(now); !got.Equal(want) {
		t.Fatalf("cutoff = %v, want %v", got, want)
	}
	file := mediaFile{modified: now, dates: []dateCandidate{
		{"future", "2026:02:28 14:00:00+02:00"},
		{"capture", "2024:02:28 14:00:00.123+02:00"},
	}}
	date, source := captureDate(&file, now)
	if source != "capture" || !date.Equal(want.AddDate(0, 0, -1).Add(123*time.Millisecond)) {
		t.Fatalf("capture date = %v (%s)", date, source)
	}
	file.dates = nil
	if date, source := captureDate(&file, now); !date.Equal(now) || source != "Filesystem mtime" {
		t.Fatalf("fallback = %v (%s)", date, source)
	}
}

func TestPolicyAndProjection(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	r := newReport("/pictures", now)
	portrait := mediaFile{kind: photo, bytes: 800_000, width: 1000, height: 1500, modified: r.cutoff.Add(-time.Second)}
	r.add(&portrait)
	recent := mediaFile{kind: photo, bytes: 200_000, width: 1000, height: 1500, modified: r.cutoff}
	r.add(&recent)
	exactlyGB := mediaFile{kind: video, bytes: largeVideoBytes, width: 1080, height: 1920, duration: 100, modified: r.cutoff}
	r.add(&exactlyGB)
	overGB := exactlyGB
	overGB.bytes++
	overGB.modified = now.Add(time.Second)
	r.add(&overGB)
	oldAndLarge := overGB
	oldAndLarge.modified = r.cutoff.Add(-time.Second)
	oldAndLarge.duration = 0
	r.add(&oldAndLarge)
	unknownAge := portrait
	unknownAge.modified = now.Add(time.Second)
	r.add(&unknownAge)

	if r.originals != (tally{2, 1_000_200_000}) || r.convertVideo != (tally{2, 2_000_000_002}) ||
		r.oversized != r.convertVideo || r.unknownPolicy != (tally{1, 800_000}) {
		t.Fatalf("incorrect policy totals: retained=%+v converted=%+v oversized=%+v unknown=%+v",
			r.originals, r.convertVideo, r.oversized, r.unknownPolicy)
	}
	if got := r.projectedBytes(2); got != 2_027_881_251 {
		t.Fatalf("projection = %.0f", got)
	}
	if got := r.videos.resolutions["1080p"].count; got != 3 {
		t.Fatalf("1080p count = %d, want 3", got)
	}
	if avg, median := r.photos.sizeStats(); avg != 600_000 || median != 800_000 {
		t.Fatalf("photo average = %f, median = %f", avg, median)
	}
	if got := jpegBytes(4032, 3024); got != 589_824 {
		t.Fatalf("large photo estimate = %f", got)
	}
}

func TestProbeSelectsMotionVideo(t *testing.T) {
	const payload = `{
	  "streams": [
	    {"codec_type":"video", "codec_name":"mjpeg", "disposition":{"attached_pic":1}},
	    {"codec_type":"video", "codec_name":"h264", "width":1920, "height":1080,
	     "r_frame_rate":"30000/1001", "avg_frame_rate":"0/0", "duration":"1.75",
	     "side_data_list":[{"rotation":-90}], "disposition":{"default":1}},
	    {"codec_type":"video", "codec_name":"vp8"}
	  ],
	  "format":{"duration":"N/A", "tags":{"creation_time":"2023-02-28T15:00:00Z"}}
	}`
	var info probeResult
	if err := json.Unmarshal([]byte(payload), &info); err != nil {
		t.Fatal(err)
	}
	file := mediaFile{kind: video}
	file.applyVideo(info)
	if file.codec != "h264" || file.width != 1080 || file.height != 1920 || file.frameRate != "29.97" || file.duration != 1.75 {
		t.Fatalf("unexpected video details: %+v", file)
	}
}

func TestPhotoAndUnsupportedMetadata(t *testing.T) {
	tests := []struct {
		path, metadata string
		kind           mediaKind
		format         string
		width, height  int
	}{
		{"IMG.HEIC", `{"File:FileType":"HEIC","File:MIMEType":"image/heic","Composite:ImageSize":"4032 3024","QuickTime:Rotation":3}`, photo, "HEIC", 3024, 4032},
		{"._IMG.HEIC", `{"File:FileType":"MacOS","File:MIMEType":"application/unknown"}`, other, "MacOS", 0, 0},
		{"damaged.mp4", `{"ExifTool:Error":"Unknown file type"}`, video, "Unknown", 0, 0},
		{"unknown.bin", `{"ExifTool:Error":"Unknown file type"}`, unrecognized, "Unknown", 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			var metadata tags
			if err := json.Unmarshal([]byte(tt.metadata), &metadata); err != nil {
				t.Fatal(err)
			}
			file := mediaFile{path: tt.path}
			file.applyMetadata(metadata)
			if file.kind != tt.kind || file.format != tt.format || file.width != tt.width || file.height != tt.height {
				t.Fatalf("unexpected metadata: %+v", file)
			}
		})
	}
}

func TestDecodeInterruptedMetadataBatch(t *testing.T) {
	output := []byte(`[{"SourceFile":"/first.jpg","File:FileType":"JPEG"},
		{"SourceFile":"/second.jpg","File:FileTy`)
	rows, err := decodeMetadataRows(output)
	if err == nil || len(rows) != 1 || rows["/first.jpg"].value("File:FileType") != "JPEG" {
		t.Fatalf("interrupted batch: rows=%v error=%v", rows, err)
	}
}

func TestStatsCommand(t *testing.T) {
	for _, tool := range []string{"exiftool", "ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("fixture requires %s: %v", tool, err)
		}
	}
	root := t.TempDir()
	path := filepath.Join(root, "-älbum\nphoto.data")
	writeJPEG := func() {
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		err = jpeg.Encode(file, image.NewRGBA(image.Rect(0, 0, 16, 8)), nil)
		closeErr := file.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("write JPEG: encode=%v close=%v", err, closeErr)
		}
	}
	writeJPEG()
	command := func(tool string, args ...string) {
		t.Helper()
		if data, err := exec.Command(tool, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", tool, err, data)
		}
	}
	command("exiftool", "-config", "", "-overwrite_original", "-DateTimeOriginal=2001:02:03 04:05:06", path)
	command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=size=64x32:rate=25:duration=1",
		"-c:v", "mpeg4", "-threads", "1", filepath.Join(root, "vidéo.mp4"))
	command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "anullsrc", "-t", "1", "-c:a", "aac",
		filepath.Join(root, "audio.mp4"))
	if err := os.Symlink(path, filepath.Join(root, "link.jpg")); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out, progress bytes.Buffer
	if err := Run(context.Background(), []string{"--stats", "--source", root, "--workers", "2"}, &out, &progress); err != nil {
		t.Fatal(err)
	}
	body := out.String()
	for _, expected := range []string{
		"Photos                        1", "Videos                        1",
		"EXIF capture", "16x8", "Below 720p", "mpeg4",
		"Symlinks and other nonregular entries skipped: 1",
		"Files with inspection warnings or failures: 0", "Traversal errors: 0",
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("report missing %q in\n%s", expected, body)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("fixture changed: %v", err)
	}
}
