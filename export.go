package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func exportSamples(ctx context.Context, out io.Writer, source, destination string, files []mediaFile, now time.Time) error {
	entries, err := buildExportPlan(source, files, now)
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
		if err := renderExport(ctx, filepath.Join(source, entry.source), output, entry); err != nil {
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

func renderExport(ctx context.Context, source, output string, entry exportEntry) error {
	var err error
	switch entry.action {
	case copyOriginal:
		err = copyMedia(source, output)
	case reducePhoto:
		err = runMediaTool(ctx, "", magickCommand, source, "-auto-orient",
			"-resize", fmt.Sprintf("%dx%d>", photoLongestEdge, photoLongestEdge),
			"-quality", fmt.Sprint(photoJPEGQuality), "+adjoin", output)
	case reduceVideo:
		err = encodeVideo(ctx, source, output, entry.shortEdge)
	default:
		return fmt.Errorf("unsupported action %q", entry.action)
	}
	if err != nil {
		return err
	}
	return embedSidecar(ctx, output, entry)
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

func encodeVideo(ctx context.Context, source, output string, shortEdge int) error {
	// FFmpeg applies display rotation before the filter. Bound each axis so
	// neither landscape nor portrait media is enlarged.
	filter := fmt.Sprintf("scale=w='min(iw,if(gte(dar,1),%d,%d))':h='min(ih,if(gte(dar,1),%d,%d))':force_original_aspect_ratio=decrease:force_divisible_by=2:reset_sar=1,format=yuv420p",
		videoLongEdge, videoShortEdge, videoShortEdge, videoLongEdge)
	for pass, target := range []string{"pass-1." + videoContainer, filepath.Base(output)} {
		params := fmt.Sprintf("pass=%d:stats=encode.log:log-level=error", pass+1)
		if shortEdge < x265CutreeMinEdge {
			// Some libx265 builds crash with CU-tree enabled on tiny inputs.
			params += ":no-cutree=1"
		}
		args := []string{"-nostdin", "-v", "error", "-xerror", "-i", source,
			"-map", "0:V:0", "-map", "0:a:0?", "-vf", filter,
			"-c:v", videoEncoder, "-preset", videoPreset, "-b:v", fmt.Sprintf("%dk", videoBitrateKbps),
			"-x265-params", params,
			"-tag:v", "hvc1", "-c:a", videoAudioEncoder, "-b:a", fmt.Sprintf("%dk", audioBitrateKbps),
			"-movflags", "+faststart", target}
		if err := runMediaTool(ctx, filepath.Dir(output), ffmpegCommand, args...); err != nil {
			return err
		}
	}
	return nil
}

func embedSidecar(ctx context.Context, output string, entry exportEntry) error {
	xmpDate := entry.date.Format("2006:01:02 15:04:05.999999999Z07:00")
	xmpFields := []string{
		"-XMP-dc:Subject", "-XMP-lr:HierarchicalSubject", "-XMP-digiKam:TagsList",
		"-XMP-dc:Description", "-XMP-dc:Title", "-XMP-xmp:Rating",
		"-XMP-exif:GPSLatitude", "-XMP-exif:GPSLongitude", "-XMP-exif:GPSAltitude", "-XMP-exif:GPSAltitudeRef"}
	args := []string{"-config", "", "-m", "-overwrite_original", "-api", "QuickTimeUTC=1"}
	// Clear fields managed by the sidecar before copying current values. A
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
	args = append(args, "-TagsFromFile", entry.sidecar)
	args = append(args, xmpFields...)
	args = append(args, "-XMP-exif:DateTimeOriginal="+xmpDate, "-XMP-photoshop:DateCreated="+xmpDate)
	if entry.kind == video {
		args = append(args, "-Keys:CreationDate="+xmpDate,
			"-QuickTime:CreateDate="+entry.date.UTC().Format("2006:01:02 15:04:05")+"+00:00",
			"-Keys:Title<XMP-dc:Title", "-Keys:Description<XMP-dc:Description", "-Keys:Keywords<XMP-dc:Subject",
			"-Keys:GPSCoordinates<${XMP-exif:GPSLatitude#} ${XMP-exif:GPSLongitude#}")
	} else {
		args = append(args,
			"-EXIF:DateTimeOriginal="+entry.date.Format("2006:01:02 15:04:05"),
			"-EXIF:OffsetTimeOriginal="+entry.date.Format("-07:00"),
			"-EXIF:GPSLatitude<XMP-exif:GPSLatitude", "-EXIF:GPSLongitude<XMP-exif:GPSLongitude",
			"-EXIF:GPSLatitudeRef<Composite:GPSLatitudeRef", "-EXIF:GPSLongitudeRef<Composite:GPSLongitudeRef",
			"-EXIF:GPSAltitude<XMP-exif:GPSAltitude", "-EXIF:GPSAltitudeRef<XMP-exif:GPSAltitudeRef")
		if jpeg {
			args = append(args, "-IPTC:CodedCharacterSet=UTF8", "-IPTC:Keywords<XMP-dc:Subject",
				"-IPTC:ObjectName<XMP-dc:Title", "-IPTC:Caption-Abstract<XMP-dc:Description")
		}
		if entry.action == reducePhoto {
			args = append(args, "-EXIF:Orientation#=1", "-XMP-tiff:Orientation#=1")
		}
	}
	return runMediaTool(ctx, "", exifToolCommand, append(args, "--", output)...)
}

func runMediaTool(ctx context.Context, dir, tool string, args ...string) error {
	command := exec.CommandContext(ctx, tool, args...)
	command.Dir = dir
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w: %s", tool, err, strings.TrimSpace(string(output)))
	}
	if tool == ffmpegCommand && len(output) != 0 {
		return fmt.Errorf("%s: %s", tool, strings.TrimSpace(string(output)))
	}
	return nil
}
