package main

import "time"

const (
	defaultSource     = "/home/christoph/Pictures"
	exportSource      = defaultSource + "/digiKam"
	exportDestination = defaultSource + "/MobileMedia"

	retentionMonths       = 6
	largeVideoBytes int64 = 1_000_000_000

	photoLongestEdge  = 2048
	photoExtension    = ".jpg"
	photoJPEGQuality  = 85
	videoLongEdge     = 1280
	videoShortEdge    = 720
	videoContainer    = "mp4"
	videoEncoder      = "libx265"
	videoPreset       = "medium"
	videoAudioEncoder = "aac"
	videoBitrateKbps  = 1000
	audioBitrateKbps  = 128
	x265CutreeMinEdge = 64

	// Storage estimates use a JPEG size model and a 4:3 fallback for missing dimensions.
	jpegBitsPerPixel    = 1.5
	fallbackPhotoWidth  = photoLongestEdge
	fallbackPhotoHeight = fallbackPhotoWidth * 3 / 4

	defaultWorkers         = 6
	metadataBatchFiles     = 256
	metadataBatchArgBytes  = 64 * 1024
	metadataRetryFiles     = 32
	metadataTimeout        = 5 * time.Minute
	videoInspectionTimeout = 30 * time.Second
	progressInterval       = 5 * time.Second
	maxIssueExamples       = 12

	// Review unexpectedly large source losses before pruning the archive.
	largePruneMinFiles = 10
	largePrunePercent  = 10

	exifToolCommand = "exiftool"
	ffprobeCommand  = "ffprobe"
	ffmpegCommand   = "ffmpeg"
	magickCommand   = "magick"
)

var (
	projectionVideoBitratesKbps = [...]int{videoBitrateKbps, 1500, 2000, 2500, 3000}
	photoExtensions             = extensionSet("jpg jpeg jpe jfif heic heif hif avif png webp gif bmp tif tiff dng cr2 cr3 nef nrw arw raf orf rw2 pef srw x3f jxl jp2 j2k psd xcf ico")
	videoExtensions             = extensionSet("mp4 mov avi mkv webm m4v mpg mpeg mts m2ts ts vob wmv asf 3gp 3g2 flv ogv mxf divx rm rmvb mpeg4")
)
