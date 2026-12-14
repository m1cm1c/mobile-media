package internal

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type tally struct {
	count int
	bytes int64
}

func (t *tally) add(bytes int64) {
	t.count++
	t.bytes += bytes
}

type distribution map[string]tally

func (d distribution) add(key string, bytes int64) {
	if key == "" {
		key = "Unknown"
	}
	total := d[key]
	total.add(bytes)
	d[key] = total
}

type mediaStats struct {
	total                             tally
	sizes                             []int64
	formats, resolutions, dates, ages distribution
}

func newMediaStats() mediaStats {
	return mediaStats{
		formats: make(distribution), resolutions: make(distribution),
		dates: make(distribution), ages: make(distribution),
	}
}

func (s *mediaStats) add(file *mediaFile, age, dateSource string) {
	s.total.add(file.bytes)
	s.sizes = append(s.sizes, file.bytes)
	s.formats.add(file.format, file.bytes)
	s.dates.add(dateSource, file.bytes)
	s.ages.add(age, file.bytes)
}

func (s *mediaStats) sizeStats() (average, median float64) {
	n := len(s.sizes)
	if n == 0 {
		return 0, 0
	}
	slices.Sort(s.sizes)
	median = float64(s.sizes[n/2])
	if n%2 == 0 {
		median = (float64(s.sizes[n/2-1]) + median) / 2
	}
	return float64(s.total.bytes) / float64(n), median
}

type issues struct {
	count    int
	examples []string
}

func (i *issues) add(path, message string) {
	i.count++
	if len(i.examples) < maxIssueExamples {
		i.examples = append(i.examples, fmt.Sprintf("%q: %s", path, message))
	}
}

type collectionReport struct {
	root                                   string
	now, cutoff                            time.Time
	photos, videos                         mediaStats
	regular                                tally
	otherFormats, unknownFormats           distribution
	codecs, frameRates                     distribution
	traversal                              traversalStats
	metadataUnavailable                    tally
	inspectionIssues                       issues
	videoDuration, projectedSeconds        float64
	videoWithDuration, oversized           tally
	convertVideo                           tally
	originals, unknownPolicy               tally
	missingPhotoSize, missingVideoDuration tally
	projectedPhotoBytes                    float64
}

func newReport(root string, now time.Time) collectionReport {
	return collectionReport{
		root: root, now: now, cutoff: retentionCutoff(now),
		photos: newMediaStats(), videos: newMediaStats(),
		otherFormats: make(distribution), unknownFormats: make(distribution),
		codecs: make(distribution), frameRates: make(distribution),
	}
}

func retentionCutoff(now time.Time) time.Time {
	first := time.Date(now.Year(), now.Month()-retentionMonths, 1, now.Hour(), now.Minute(), now.Second(), now.Nanosecond(), now.Location())
	lastDay := time.Date(first.Year(), first.Month()+1, 0, 12, 0, 0, 0, now.Location()).Day()
	return first.AddDate(0, 0, min(now.Day(), lastDay)-1)
}

const unknownAge = "Unknown age"

var (
	recentAge = fmt.Sprintf("Up to %d months", retentionMonths)
	olderAge  = fmt.Sprintf("Older than %d months", retentionMonths)
)

func (r *collectionReport) add(file *mediaFile) {
	r.regular.add(file.bytes)
	if file.metadataUnavailable {
		r.metadataUnavailable.add(file.bytes)
	}
	problems := slices.Clone(file.problems)
	switch file.kind {
	case other:
		r.otherFormats.add(file.format, file.bytes)
	case unrecognized:
		key := extension(file.path)
		if key == "" {
			key = "(no extension)"
		}
		r.unknownFormats.add(key, file.bytes)
	case photo, video:
		date, source := captureDate(file, r.now)
		age := recentAge
		if date.IsZero() {
			age = unknownAge
		} else if date.Before(r.cutoff) {
			age = olderAge
		}
		if file.width <= 0 || file.height <= 0 {
			problems = append(problems, "dimensions unavailable")
		}
		if file.kind == photo {
			r.addPhoto(file, age, source)
		} else {
			r.addVideo(file, age, source)
			if file.duration == 0 {
				problems = append(problems, "duration unavailable")
			}
			if file.codec == "" || file.codec == "unknown" {
				problems = append(problems, "codec unavailable")
			}
			if file.frameRate == "" || file.frameRate == "Unknown" {
				problems = append(problems, "frame rate unavailable")
			}
		}
	}
	if len(problems) > 0 {
		path, err := filepath.Rel(r.root, file.path)
		if err != nil {
			path = file.path
		}
		r.inspectionIssues.add(path, strings.Join(problems, "; "))
	}
}

func (r *collectionReport) addPhoto(file *mediaFile, age, source string) {
	r.photos.add(file, age, source)
	resolution := "Unknown"
	if file.width > 0 && file.height > 0 {
		resolution = fmt.Sprintf("%dx%d", file.width, file.height)
	}
	r.photos.resolutions.add(resolution, file.bytes)
	switch {
	case file.needsConversion(age == olderAge):
		if resolution == "Unknown" {
			r.missingPhotoSize.add(file.bytes)
			r.projectedPhotoBytes += jpegBytes(fallbackPhotoWidth, fallbackPhotoHeight)
		} else {
			r.projectedPhotoBytes += jpegBytes(file.width, file.height)
		}
	case age == recentAge:
		r.originals.add(file.bytes)
	case age == unknownAge:
		r.unknownPolicy.add(file.bytes)
	}
}

func (r *collectionReport) addVideo(file *mediaFile, age, source string) {
	r.videos.add(file, age, source)
	r.videos.resolutions.add(videoResolution(file.width, file.height), file.bytes)
	r.codecs.add(file.codec, file.bytes)
	r.frameRates.add(file.frameRate, file.bytes)
	if file.duration > 0 {
		r.videoDuration += file.duration
		r.videoWithDuration.add(file.bytes)
	}
	if file.oversizedVideo() {
		r.oversized.add(file.bytes)
	}
	switch {
	case file.needsConversion(age == olderAge):
		r.convertVideo.add(file.bytes)
		r.projectedSeconds += file.duration
		if file.duration == 0 {
			r.missingVideoDuration.add(file.bytes)
		}
	case age == recentAge:
		r.originals.add(file.bytes)
	default:
		r.unknownPolicy.add(file.bytes)
	}
}

func videoResolution(width, height int) string {
	switch edge := min(width, height); {
	case edge >= 4320:
		return "8K and above"
	case edge >= 2160:
		return "4K"
	case edge >= 1440:
		return "1440p"
	case edge >= 1080:
		return "1080p"
	case edge >= 720:
		return "720p"
	case edge > 0:
		return "Below 720p"
	default:
		return "Unknown"
	}
}

func jpegBytes(width, height int) float64 {
	scale := min(1.0, float64(photoLongestEdge)/float64(max(width, height)))
	return float64(width) * float64(height) * scale * scale * jpegBitsPerPixel / 8
}

func (r *collectionReport) projectedBytes(videoMbps float64) float64 {
	const audioMbps = audioBitrateKbps / 1000.0
	return float64(r.originals.bytes+r.missingVideoDuration.bytes+r.unknownPolicy.bytes) +
		r.projectedPhotoBytes + r.projectedSeconds*(videoMbps+audioMbps)*1_000_000/8
}
