package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type mediaKind int

const (
	other mediaKind = iota
	unrecognized
	photo
	video
)

type mediaFile struct {
	path, format, codec, frameRate string
	bytes                          int64
	modified                       time.Time
	dates                          []dateCandidate
	kind                           mediaKind
	width, height                  int
	duration                       float64
	problems                       []string
	metadataUnavailable            bool
}

type dateCandidate struct {
	label, value string
}

var photoExtensions = extensionSet("jpg jpeg jpe jfif heic heif hif avif png webp gif bmp tif tiff dng cr2 cr3 nef nrw arw raf orf rw2 pef srw x3f jxl jp2 j2k psd xcf ico")
var videoExtensions = extensionSet("mp4 mov avi mkv webm m4v mpg mpeg mts m2ts ts vob wmv asf 3gp 3g2 flv ogv mxf divx rm rmvb mpeg4")

func extensionSet(list string) map[string]bool {
	set := make(map[string]bool)
	for _, extension := range strings.Fields(list) {
		set[extension] = true
	}
	return set
}

func extension(path string) string {
	name := filepath.Base(path)
	if strings.HasPrefix(name, ".") && strings.Count(name, ".") == 1 {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
}

func makeBatches(files []mediaFile) [][]mediaFile {
	var batches [][]mediaFile
	for start := 0; start < len(files); {
		end, argBytes := start, 0
		for end < len(files) && end-start < 256 && argBytes < 64*1024 {
			argBytes += len(files[end].path) + 1
			end++
		}
		batches = append(batches, files[start:end])
		start = end
	}
	return batches
}

type tags map[string]json.RawMessage

func (t tags) value(key string) string {
	raw := t[key]
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	if raw[0] == '"' {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	}
	return string(raw)
}

func readMetadata(ctx context.Context, files []mediaFile) {
	rows, readErr := metadataRows(ctx, files)
	for i := 0; i < len(files); i++ {
		if row, ok := rows[files[i].path]; ok {
			files[i].applyMetadata(row)
			continue
		}
		// If a batch ended early, preserve completed rows and retry only the
		// missing files in smaller groups.
		end := i + 1
		for end < len(files) && end-i < 32 && rows[files[end].path] == nil {
			end++
		}
		if len(files) > 32 && readErr != nil && ctx.Err() == nil {
			recovered, retryErr := metadataRows(ctx, files[i:end])
			for j := i; j < end; j++ {
				files[j].applyMetadataResult(recovered[files[j].path], retryErr)
			}
			i = end - 1
		} else {
			files[i].applyMetadataResult(nil, readErr)
		}
	}
}

func metadataRows(ctx context.Context, files []mediaFile) (map[string]tags, error) {
	args := []string{"-config", "", "-j", "-G1", "-n", "-api", "QuickTimeUTC=1",
		"-FileType", "-MIMEType", "-ImageSize", "-Orientation", "-Rotation",
		"-SubSecDateTimeOriginal", "-DateTimeOriginal", "-OffsetTimeOriginal",
		"-SubSecCreateDate", "-CreateDate", "-CreationDate", "-DateCreated", "-TimeCreated", "-Warning", "-Error", "--"}
	for i := range files {
		args = append(args, files[i].path)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "exiftool", args...)
	output, readErr := cmd.Output()
	byPath, decodeErr := decodeMetadataRows(output)
	if ctx.Err() != nil {
		return byPath, ctx.Err()
	}
	if readErr != nil {
		return byPath, readErr
	}
	return byPath, decodeErr
}

func decodeMetadataRows(output []byte) (map[string]tags, error) {
	decoder := json.NewDecoder(bytes.NewReader(output))
	start, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if start != json.Delim('[') {
		return nil, fmt.Errorf("ExifTool JSON did not start with an array")
	}
	rows := make(map[string]tags)
	for decoder.More() {
		var row tags
		if err := decoder.Decode(&row); err != nil {
			return rows, err
		}
		rows[row.value("SourceFile")] = row
	}
	_, err = decoder.Token()
	return rows, err
}

func (file *mediaFile) applyMetadataResult(row tags, err error) {
	file.applyMetadata(row)
	if row == nil {
		file.metadataUnavailable = true
		message := "ExifTool returned no matching file metadata"
		if err != nil {
			message += ": " + err.Error()
		}
		file.problems = append(file.problems, message)
	}
}

func (file *mediaFile) applyMetadata(t tags) {
	file.format = t.value("File:FileType")
	mime := t.value("File:MIMEType")
	ext := extension(file.path)
	if file.format == "HEIC" || file.format == "HEIF" {
		file.kind = photo
	} else if strings.HasPrefix(mime, "image/") {
		if mime != "image/svg+xml" {
			file.kind = photo
		}
	} else if strings.HasPrefix(mime, "video/") ||
		strings.HasPrefix(mime, "audio/") && (videoExtensions[ext] || file.format == "OGG") {
		file.kind = video
	} else if file.format == "" || mime == "application/octet-stream" || mime == "application/unknown" {
		switch {
		case file.format == "MacOS":
			// AppleDouble metadata, including ._ files named like photos.
		case photoExtensions[ext]:
			file.kind = photo
		case videoExtensions[ext]:
			file.kind = video
		default:
			file.kind = unrecognized
		}
	}
	if file.kind == photo || file.kind == video || file.kind == unrecognized {
		for _, key := range []string{"ExifTool:Error", "ExifTool:Warning"} {
			if value := t.value(key); value != "" {
				file.problems = append(file.problems, value)
			}
		}
	}
	if file.format == "" || file.kind != other && (mime == "application/unknown" || mime == "application/octet-stream") {
		file.format = "Unknown"
	}
	if file.kind == photo {
		_, _ = fmt.Sscan(strings.ReplaceAll(t.value("Composite:ImageSize"), "x", " "), &file.width, &file.height)
		orientation, _ := strconv.Atoi(t.value("IFD0:Orientation"))
		rotation, _ := strconv.Atoi(t.value("Composite:Rotation"))
		heifRotation, _ := strconv.Atoi(t.value("QuickTime:Rotation"))
		if orientation >= 5 && orientation <= 8 || rotation%180 != 0 || orientation == 0 && heifRotation%2 != 0 {
			file.width, file.height = file.height, file.width
		}
	}
	exifDate := t.value("ExifIFD:DateTimeOriginal")
	file.dates = []dateCandidate{
		{"EXIF capture", t.value("Composite:SubSecDateTimeOriginal")},
		{"EXIF capture", exifDate + t.value("ExifIFD:OffsetTimeOriginal")},
		{"EXIF capture", exifDate},
		{"EXIF capture", t.value("IFD0:DateTimeOriginal")},
		{"XMP capture", t.value("XMP-exif:DateTimeOriginal")},
		{"XMP capture", t.value("XMP-photoshop:DateCreated")},
		{"IPTC capture", t.value("IPTC:DateCreated") + " " + t.value("IPTC:TimeCreated")},
		{"Video capture", t.value("Keys:CreationDate")},
		{"Video capture", t.value("UserData:CreationDate")},
		{"Embedded creation", t.value("Composite:SubSecCreateDate")},
		{"Embedded creation", t.value("ExifIFD:CreateDate")},
		{"Embedded creation", t.value("XMP-xmp:CreateDate")},
		{"Embedded creation", t.value("QuickTime:CreateDate")},
		{"Embedded creation", t.value("PNG:CreationDate")},
	}
}

type probeResult struct {
	Streams []struct {
		Codec       string `json:"codec_name"`
		Type        string `json:"codec_type"`
		Width       int
		Height      int
		Average     string `json:"avg_frame_rate"`
		Nominal     string `json:"r_frame_rate"`
		Duration    string
		Tags        map[string]string
		SideData    []struct{ Rotation float64 } `json:"side_data_list"`
		Disposition struct {
			Attached int `json:"attached_pic"`
			Default  int
		}
	}
	Format struct {
		Duration string
		Tags     map[string]string
	}
}

func readVideo(ctx context.Context, file *mediaFile) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-protocol_whitelist", "file",
		"-show_entries", "stream=codec_name,codec_type,width,height,avg_frame_rate,r_frame_rate,duration:stream_disposition=attached_pic,default:stream_tags=creation_time,rotate:stream_side_data=rotation:format=duration:format_tags=creation_time",
		"-of", "json", "-i", file.path).Output()
	if err != nil {
		message := "ffprobe: " + err.Error()
		if ctx.Err() == context.DeadlineExceeded {
			message = "ffprobe timed out"
		} else if exit, ok := err.(*exec.ExitError); ok && len(exit.Stderr) > 0 {
			message = "ffprobe: " + strings.TrimSpace(string(exit.Stderr))
		}
		file.problems = append(file.problems, message)
		return
	}
	var info probeResult
	if err := json.Unmarshal(result, &info); err != nil {
		file.problems = append(file.problems, "ffprobe JSON: "+err.Error())
		return
	}
	file.applyVideo(info)
}

func (file *mediaFile) applyVideo(info probeResult) {
	selected := -1
	hasAudio := false
	for i, stream := range info.Streams {
		hasAudio = hasAudio || stream.Type == "audio"
		if stream.Type != "video" || stream.Disposition.Attached != 0 {
			continue
		}
		if selected == -1 || stream.Disposition.Default > info.Streams[selected].Disposition.Default {
			selected = i
		}
	}
	if selected < 0 {
		if hasAudio {
			file.kind = other
		} else {
			file.problems = append(file.problems, "ffprobe found no video stream")
		}
		return
	}
	stream := info.Streams[selected]
	file.codec = stream.Codec
	file.width, file.height = stream.Width, stream.Height
	rotation, _ := strconv.ParseFloat(stream.Tags["rotate"], 64)
	if len(stream.SideData) > 0 {
		rotation = stream.SideData[0].Rotation
	}
	if math.Abs(math.Mod(rotation, 180)) == 90 {
		file.width, file.height = file.height, file.width
	}
	file.frameRate = frameRate(stream.Average, stream.Nominal)
	file.duration = positiveFloat(info.Format.Duration)
	if file.duration == 0 {
		file.duration = positiveFloat(stream.Duration)
	}
	file.dates = append(file.dates, dateCandidate{"Embedded creation", info.Format.Tags["creation_time"]},
		dateCandidate{"Embedded creation", stream.Tags["creation_time"]})
}

func positiveFloat(value string) float64 {
	number, err := strconv.ParseFloat(value, 64)
	if err != nil || number <= 0 || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0
	}
	return number
}

func frameRate(rates ...string) string {
	for _, rate := range rates {
		num, den, ok := strings.Cut(rate, "/")
		numerator, denominator := positiveFloat(num), positiveFloat(den)
		if ok && numerator > 0 && denominator > 0 {
			return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", numerator/denominator), "0"), ".")
		}
	}
	return "Unknown"
}

func captureDate(file *mediaFile, now time.Time) (time.Time, string) {
	for _, candidate := range file.dates {
		if date := parseDate(candidate.value, now.Location()); !date.IsZero() && !date.After(now) {
			return date, candidate.label
		}
	}
	if !file.modified.IsZero() && !file.modified.After(now) {
		return file.modified, "Filesystem mtime"
	}
	return time.Time{}, "Unknown"
}

func parseDate(value string, zone *time.Location) time.Time {
	value = strings.TrimSpace(value)
	if len(value) < 10 {
		return time.Time{}
	}
	if value[4] == ':' && value[7] == ':' {
		value = strings.ReplaceAll(value[:10], ":", "-") + value[10:]
	}
	if len(value) > 10 && value[10] == 'T' {
		value = value[:10] + " " + value[11:]
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05Z07:00", "2006-01-02 15:04:05Z0700",
		"2006-01-02 15:04:05", "2006-01-02",
	} {
		if date, err := time.ParseInLocation(layout, value, zone); err == nil && date.Year() >= 1 {
			return date
		}
	}
	return time.Time{}
}
