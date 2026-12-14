package internal

import (
	"bufio"
	"fmt"
	"io"
	"slices"
	"time"
)

func (r *collectionReport) write(out io.Writer) error {
	w := bufio.NewWriter(out)
	fmt.Fprintf(w, "mobile-media collection statistics\nSource: %s\nScan started: %s\n%d-month cutoff: %s\n",
		r.root, r.now.Format(time.RFC3339), retentionMonths, r.cutoff.Format(time.RFC3339))
	fmt.Fprintln(w, "Sizes use decimal units (1 GB = 1,000,000,000 bytes).")
	writeTally(w, "Regular files examined", r.regular)
	fmt.Fprintf(w, "Symlinks and other nonregular entries skipped: %d\n", r.traversal.skipped)
	fmt.Fprintln(w, "\nMedia totals and share of photos plus videos")
	combined := tally{r.photos.total.count + r.videos.total.count, r.photos.total.bytes + r.videos.total.bytes}
	writeTally(w, "All photos and videos", combined)
	for _, entry := range []struct {
		name  string
		stats *mediaStats
	}{{"Photos", &r.photos}, {"Videos", &r.videos}} {
		total := entry.stats.total
		avg, median := entry.stats.sizeStats()
		fmt.Fprintf(w, "  %-22s %8d (%6.2f%%) %12s (%6.2f%%)  average %s, median %s\n",
			entry.name, total.count, percent(float64(total.count), float64(combined.count)),
			size(float64(total.bytes)), percent(float64(total.bytes), float64(combined.bytes)), size(avg), size(median))
	}

	writeDistribution(w, "Photo format", r.photos.formats)
	writeDistribution(w, "Photo dimensions (orientation applied where available)", r.photos.resolutions)
	writeDistribution(w, "Photo age", r.photos.ages, recentAge, olderAge, unknownAge)
	writeDistribution(w, "Photo date source", r.photos.dates)

	fmt.Fprintf(w, "\nVideo duration: %.2f hours across %d videos\n", r.videoDuration/3600, r.videoWithDuration.count)
	if r.videoDuration > 0 {
		fmt.Fprintf(w, "Average video bitrate (duration-weighted, whole file including audio): %.2f Mb/s\n",
			float64(r.videoWithDuration.bytes)*8/r.videoDuration/1_000_000)
	}
	writeTally(w, "Videos missing duration", tally{r.videos.total.count - r.videoWithDuration.count, r.videos.total.bytes - r.videoWithDuration.bytes})
	largeVideoLimit := fmt.Sprintf("%g GB", float64(largeVideoBytes)/1e9)
	writeTally(w, "Videos over "+largeVideoLimit, r.oversized)
	writeTally(w, "Videos requiring conversion (older or over "+largeVideoLimit+")", r.convertVideo)
	writeDistribution(w, "Video format", r.videos.formats)
	writeDistribution(w, "Video resolution (tier by shorter edge)", r.videos.resolutions,
		"8K and above", "4K", "1440p", "1080p", "720p", "Below 720p", "Unknown")
	writeDistribution(w, "Video codec", r.codecs)
	writeDistribution(w, "Video frame rate in fps (reported average, nominal if unavailable; rounded to 0.01)", r.frameRates)
	writeDistribution(w, "Video age", r.videos.ages, recentAge, olderAge, unknownAge)
	writeDistribution(w, "Video date source", r.videos.dates)

	fmt.Fprintln(w, "\nStorage projections")
	writeTally(w, "Originals retained by policy (measured)", r.originals)
	fmt.Fprintf(w, "  Older photos (estimated JPEG): %s\n", size(r.projectedPhotoBytes))
	fmt.Fprintf(w, "  Videos to reduce with known duration: %.2f hours\n", r.projectedSeconds/3600)
	fmt.Fprintf(w, "  JPEG model: fit inside a %d px longest edge without upscaling, at an assumed %g bits/pixel.\n",
		photoLongestEdge, jpegBitsPerPixel)
	fmt.Fprintf(w, "  Video model: %dp or smaller, constant average video bitrate plus %d kb/s per file for audio.\n",
		videoShortEdge, audioBitrateKbps)
	fmt.Fprintln(w, "  Estimates omit extra filesystem and synchronization overhead. No encodes were performed.")
	writeTally(w, fmt.Sprintf("Older photos modeled at %dx%d (missing dimensions)", fallbackPhotoWidth, fallbackPhotoHeight), r.missingPhotoSize)
	writeTally(w, "Videos without duration (original size used as proxy)", r.missingVideoDuration)
	writeTally(w, "Unknown policy age (original size used as proxy)", r.unknownPolicy)
	for _, kbps := range projectionVideoBitratesKbps {
		mbps := float64(kbps) / 1000
		fmt.Fprintf(w, "  %3.1f Mb/s video -> %s estimated total\n", mbps, size(r.projectedBytes(mbps)))
	}

	fmt.Fprintln(w, "\nDates prefer embedded capture and creation metadata, then filesystem mtime.")
	fmt.Fprintln(w, "Dates without zones use local time. Future dates are ignored. Date inspection uses embedded metadata and filesystem modification times.")
	writeDistribution(w, "Other recognized files by format (excluded from media totals)", r.otherFormats)
	writeDistribution(w, "Unrecognized files by extension (excluded from projections)", r.unknownFormats)
	writeTally(w, "Files with no ExifTool result", r.metadataUnavailable)
	writeIssues(w, "Files with inspection warnings or failures", r.inspectionIssues)
	writeIssues(w, "Traversal errors", r.traversal.issues)
	return w.Flush()
}

func writeDistribution(w io.Writer, title string, d distribution, ordered ...string) {
	fmt.Fprintf(w, "\n%s\n", title)
	keys := ordered
	if len(keys) == 0 {
		keys = make([]string, 0, len(d))
		for key := range d {
			keys = append(keys, key)
		}
		slices.SortFunc(keys, func(a, b string) int {
			if d[a].count != d[b].count {
				return d[b].count - d[a].count
			}
			if a < b {
				return -1
			}
			if a > b {
				return 1
			}
			return 0
		})
	}
	if len(keys) == 0 {
		fmt.Fprintln(w, "  No entries")
	}
	for _, key := range keys {
		writeTally(w, key, d[key])
	}
}

func writeTally(w io.Writer, label string, total tally) {
	fmt.Fprintf(w, "  %-58s %8d %12s\n", label, total.count, size(float64(total.bytes)))
}

func writeIssues(w io.Writer, title string, issues issues) {
	fmt.Fprintf(w, "\n%s: %d\n", title, issues.count)
	for _, example := range issues.examples {
		fmt.Fprintf(w, "  %s\n", example)
	}
	if left := issues.count - len(issues.examples); left > 0 {
		fmt.Fprintf(w, "  … %d further entries\n", left)
	}
}

func percent(part, whole float64) float64 {
	if whole == 0 {
		return 0
	}
	return 100 * part / whole
}

func size(bytes float64) string {
	switch {
	case bytes >= 1e9:
		return fmt.Sprintf("%.2f GB", bytes/1e9)
	case bytes >= 1e6:
		return fmt.Sprintf("%.2f MB", bytes/1e6)
	case bytes >= 1e3:
		return fmt.Sprintf("%.2f kB", bytes/1e3)
	default:
		return fmt.Sprintf("%.0f B", bytes)
	}
}
