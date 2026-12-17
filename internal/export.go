package internal

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func exportSamples(ctx context.Context, out, progress io.Writer, source, destination string, files []mediaFile, catalog map[string]catalogMetadata, now time.Time) error {
	entries, err := buildExportPlan(source, files, catalog, now)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return fmt.Errorf("no media found in sample source %q", source)
	}
	for _, entry := range entries {
		if entry.action == blocked {
			return fmt.Errorf("cannot export %q: %s", entry.source, entry.reason)
		}
		reason, err := destinationConflict(destination, entry.target)
		if err != nil {
			return err
		}
		if reason != "" {
			return fmt.Errorf("cannot export %q: %s", entry.target, reason)
		}
	}

	if err := os.MkdirAll(destination, 0755); err != nil {
		return err
	}
	root, err := os.OpenRoot(destination)
	if err != nil {
		return err
	}
	defer root.Close()

	staging, err := os.MkdirTemp(destination, ".mobile-media-")
	if err != nil {
		return err
	}
	defer root.RemoveAll(filepath.Base(staging))
	for i, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		work := filepath.Join(staging, fmt.Sprint(i))
		if err := os.Mkdir(work, 0700); err != nil {
			return err
		}
		output := filepath.Join(work, "media"+filepath.Ext(entry.target))
		if err := renderExport(ctx, progress, filepath.Join(source, entry.source), output, entry); err != nil {
			return fmt.Errorf("export %q: %w", entry.source, err)
		}
		if err := root.MkdirAll(filepath.Dir(entry.target), 0755); err != nil {
			return err
		}
		staged := filepath.Join(filepath.Base(staging), fmt.Sprint(i), filepath.Base(output))
		if err := root.Link(staged, entry.target); err != nil {
			return fmt.Errorf("publish %q: %w", entry.target, err)
		}
		if err := root.Remove(staged); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(out, "%s %q\n", entry.action, entry.target); err != nil {
			return err
		}
	}
	return nil
}

func renderExport(ctx context.Context, progress io.Writer, source, output string, entry exportEntry) error {
	var err error
	switch entry.action {
	case copyOriginal:
		err = copyMedia(source, output)
	case reducePhoto:
		err = runMediaTool(ctx, "", magickCommand, source, "-auto-orient",
			"-resize", fmt.Sprintf("%dx%d>", photoLongestEdge, photoLongestEdge),
			"-quality", fmt.Sprint(photoJPEGQuality), "+adjoin", output)
	case reduceVideo:
		err = encodeVideo(ctx, progress, source, output, entry.shortEdge)
	default:
		return fmt.Errorf("unsupported action %q", entry.action)
	}
	if err != nil {
		return err
	}
	return embedCatalogMetadata(ctx, output, entry)
}

func copyMedia(source, output string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	closeErr := out.Close()
	if err != nil {
		return err
	}
	return closeErr
}

const aacChannelDiagnostic = `\[aac @ 0x[0-9a-f]+\] channel element [0-9]+\.[0-9]+ (?:is not allocated|duplicate)`
const aacDecoderDiagnostic = `\[aist#[0-9]+:[0-9]+/aac @ 0x[0-9a-f]+\] \[dec:aac @ 0x[0-9a-f]+\] `
const aacEncoderDiagnostic = `\[aost#[0-9]+:[0-9]+/aac @ 0x[0-9a-f]+\] `
const outputMuxerDiagnostic = `\[out#[0-9]+/mp4 @ 0x[0-9a-f]+\] `

// shortcut: matches FFmpeg's observed AAC diagnostics, update the matcher if a supported build changes them.
var recoverableAACDiagnostics = regexp.MustCompile(`^(?:(?:` + aacChannelDiagnostic + `(?:\n| ))+` +
	aacDecoderDiagnostic + `Error submitting packet to decoder: Invalid data found when processing input` +
	`(?:\n(?:` +
	aacDecoderDiagnostic + `(?:Error processing packet in decoder: Invalid data found when processing input|(?:Task finished with error code:|Terminating thread with return code) -1094995529 \(Invalid data found when processing input\))|` +
	aacEncoderDiagnostic + `(?:\[enc:aac @ 0x[0-9a-f]+\] Could not open encoder before EOF|(?:Task finished with error code:|Terminating thread with return code) -22 \(Invalid argument\))|` +
	outputMuxerDiagnostic + `Nothing was written into output file, because at least one of its streams received no packets\.` +
	`))*(?:\n|$))+$`)

func encodeVideo(ctx context.Context, progress io.Writer, source, output string, shortEdge int) error {
	// FFmpeg applies display rotation before the filter. Bound each axis so
	// neither landscape nor portrait media is enlarged.
	filter := fmt.Sprintf("scale=w='min(iw,if(gte(dar,1),%d,%d))':h='min(ih,if(gte(dar,1),%d,%d))':force_original_aspect_ratio=decrease:force_divisible_by=2:reset_sar=1,format=yuv420p",
		videoLongEdge, videoShortEdge, videoShortEdge, videoLongEdge)
	work := filepath.Dir(output)
	recoverAAC := false
	for pass, target := range []string{"pass-1." + videoContainer, filepath.Base(output)} {
		params := fmt.Sprintf("pass=%d:stats=encode.log:log-level=error", pass+1)
		if shortEdge < x265CutreeMinEdge {
			// Some libx265 builds crash with CU-tree enabled on tiny inputs.
			params += ":no-cutree=1"
		}
		args := []string{"-nostdin", "-v", "error", "-i", source,
			"-map", "0:V:0", "-map", "0:a:0?", "-vf", filter,
			"-c:v", videoEncoder, "-preset", videoPreset, "-b:v", fmt.Sprintf("%dk", videoBitrateKbps),
			"-x265-params", params,
			"-tag:v", "hvc1", "-c:a", videoAudioEncoder, "-b:a", fmt.Sprintf("%dk", audioBitrateKbps),
			"-movflags", "+faststart", target}
		if !recoverAAC {
			diagnostics, err := runMediaToolObserved(ctx, work, ffmpegCommand, nil, slices.Concat([]string{"-xerror"}, args)...)
			if err == nil {
				continue
			}
			if ctx.Err() != nil || !recoverableAACDiagnostics.MatchString(diagnostics) {
				return err
			}
			recoverAAC = true
		}
		// A failed strict pass can leave a partial output in this file's staging directory.
		if _, err := runMediaToolObserved(ctx, work, ffmpegCommand, recoverableAACDiagnostics.MatchString, slices.Concat([]string{"-y"}, args)...); err != nil {
			return err
		}
	}
	if recoverAAC {
		fmt.Fprintf(progress, "Warning: skipping unreadable AAC audio in %q\n", source)
	}
	return nil
}

func embedCatalogMetadata(ctx context.Context, output string, entry exportEntry) error {
	xmpDate := entry.date.Format("2006:01:02 15:04:05.999999999Z07:00")
	xmpFields := []string{
		"-XMP-dc:Subject", "-XMP-lr:HierarchicalSubject", "-XMP-digiKam:TagsList",
		"-XMP-dc:Description", "-XMP-dc:Title", "-XMP-xmp:Rating",
		"-XMP-exif:GPSLatitude", "-XMP-exif:GPSLongitude", "-XMP-exif:GPSAltitude", "-XMP-exif:GPSAltitudeRef"}
	args := []string{"-config", "", "-m", "-overwrite_original", "-api", "QuickTimeUTC=1"}
	// Clear managed fields before writing current values. A
	// field removed from digiKam must also disappear from a mobile copy.
	for _, field := range xmpFields {
		args = append(args, field+"=")
	}
	jpeg := entry.action == reducePhoto || strings.EqualFold(filepath.Ext(output), photoExtension)
	if entry.kind == video {
		args = append(args, "-Keys:Title=", "-Keys:Description=", "-Keys:Keywords=", "-Keys:GPSCoordinates=", "-UserData:GPSCoordinates=")
	} else {
		args = append(args, "-GPS:GPSLatitude=", "-GPS:GPSLongitude=", "-GPS:GPSLatitudeRef=", "-GPS:GPSLongitudeRef=", "-GPS:GPSAltitude=", "-GPS:GPSAltitudeRef=")
		if jpeg {
			args = append(args, "-IPTC:Keywords=", "-IPTC:ObjectName=", "-IPTC:Caption-Abstract=")
		}
	}
	metadata := entry.metadata
	write := func(field, value string) {
		if value != "" {
			args = append(args, field+"="+value)
		}
	}
	var subjects []string
	for _, tag := range metadata.Tags {
		subjects = append(subjects, tag.Name)
		args = append(args, "-XMP-digiKam:TagsList="+tag.Path,
			"-XMP-lr:HierarchicalSubject="+strings.ReplaceAll(tag.Path, "/", "|"))
	}
	slices.Sort(subjects)
	subjects = slices.Compact(subjects)
	for _, subject := range subjects {
		args = append(args, "-XMP-dc:Subject="+subject)
	}
	write("-XMP-dc:Title", metadata.Title)
	write("-XMP-dc:Description", metadata.Caption)
	if metadata.Rating != nil && *metadata.Rating >= 0 {
		write("-XMP-xmp:Rating", strconv.Itoa(*metadata.Rating))
	}
	args = append(args, "-XMP-exif:DateTimeOriginal="+xmpDate, "-XMP-photoshop:DateCreated="+xmpDate)
	if entry.kind == video {
		args = append(args, "-Keys:CreationDate="+xmpDate,
			"-QuickTime:CreateDate="+entry.date.UTC().Format("2006:01:02 15:04:05")+"+00:00")
		write("-Keys:Title", metadata.Title)
		write("-Keys:Description", metadata.Caption)
		write("-Keys:Keywords", strings.Join(subjects, ", "))
	} else {
		args = append(args,
			"-EXIF:DateTimeOriginal="+entry.date.Format("2006:01:02 15:04:05"),
			"-EXIF:OffsetTimeOriginal="+entry.date.Format("-07:00"))
		if jpeg {
			args = append(args, "-IPTC:CodedCharacterSet=UTF8")
			for _, subject := range subjects {
				args = append(args, "-IPTC:Keywords="+subject)
			}
			write("-IPTC:ObjectName", metadata.Title)
			write("-IPTC:Caption-Abstract", metadata.Caption)
		}
		if entry.action == reducePhoto {
			args = append(args, "-EXIF:Orientation#=1", "-XMP-tiff:Orientation#=1")
		}
	}
	number := func(value float64) string { return strconv.FormatFloat(value, 'f', -1, 64) }
	if metadata.Latitude != nil && metadata.Longitude != nil {
		lat, lon := *metadata.Latitude, *metadata.Longitude
		write("-XMP-exif:GPSLatitude", number(lat))
		write("-XMP-exif:GPSLongitude", number(lon))
		if entry.kind == video {
			write("-Keys:GPSCoordinates", number(lat)+" "+number(lon))
		} else {
			write("-GPS:GPSLatitude", number(math.Abs(lat)))
			write("-GPS:GPSLongitude", number(math.Abs(lon)))
			write("-GPS:GPSLatitudeRef", number(lat))
			write("-GPS:GPSLongitudeRef", number(lon))
		}
	}
	if metadata.Altitude != nil {
		alt := *metadata.Altitude
		ref := "0"
		if alt < 0 {
			ref = "1"
		}
		write("-XMP-exif:GPSAltitude", number(math.Abs(alt)))
		write("-XMP-exif:GPSAltitudeRef#", ref)
		if entry.kind != video {
			write("-GPS:GPSAltitude", number(math.Abs(alt)))
			write("-GPS:GPSAltitudeRef#", ref)
		}
	}
	return runMediaTool(ctx, "", exifToolCommand, append(args, "--", output)...)
}

func runMediaTool(ctx context.Context, dir, tool string, args ...string) error {
	_, err := runMediaToolObserved(ctx, dir, tool, nil, args...)
	return err
}

func runMediaToolObserved(ctx context.Context, dir, tool string, accept func(string) bool, args ...string) (string, error) {
	command := exec.CommandContext(ctx, tool, args...)
	command.Dir = dir
	output, err := command.CombinedOutput()
	diagnostics := strings.TrimSpace(string(output))
	if err != nil {
		return diagnostics, fmt.Errorf("%s: %w: %s", tool, err, diagnostics)
	}
	if tool == ffmpegCommand && len(output) != 0 {
		if accept == nil || !accept(diagnostics) {
			return diagnostics, fmt.Errorf("%s: %s", tool, diagnostics)
		}
	}
	return diagnostics, nil
}
