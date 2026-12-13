# mobile-media

`mobile-media --stats` analyzes a collection recursively and estimates the size of a mobile archive. It reads the source files and prints a report. Progress goes to standard error. The current milestone covers collection analysis.

## Run the analysis

Install Go 1.27 or later, ExifTool, and FFprobe, then run:

```sh
go run . --stats
```

The default source is `/home/christoph/Pictures`. Use `--source` to select another directory, or `--workers` to change the maximum number of concurrent inspection processes. The scan inspects regular files and skips symlinks inside the source. A large collection stored on a hard drive can take tens of minutes to scan.

The default estimate covers the entire Pictures directory, including media outside digiKam. The future mobile archive will draw only from `/home/christoph/Pictures/digiKam` and use `/home/christoph/Pictures/MobileMedia` as its destination. Edit the defaults and export settings in [config.go](config.go).

```sh
go run . --stats --source /path/to/collection > collection-stats.txt
```

## Read the report

Media format comes from ExifTool when it recognizes the file. A known media extension lets the scan account for a damaged or unsupported file even if ExifTool cannot identify it. FFprobe inspects video streams, including their duration, resolution, codec, and frame rate. Audio without a motion-video stream is excluded from the media totals.

Age uses embedded capture or creation dates when available and filesystem modification time otherwise. The cutoff is six calendar months before the scan started. The report shows date sources so you can gauge how many age assignments rely on modification time. Standalone sidecars and digiKam database entries are outside this inspection pass.

The projection adds the measured size of recent originals to a JPEG size model for older photos and several bitrate scenarios for videos that need conversion. The report gives the assumptions and shows where original size serves as a proxy for missing metadata. GB and Mb/s are decimal units.

## Preview an export

`go run . --dry-run` previews the initial mobile archive using the digiKam source and MobileMedia destination from `config.go`. Use `--source` and `--destination` to preview a different pair.

Each media file needs a `filename.ext.xmp` sidecar with an XMP capture date. The preview flags missing sidecars, missing dates, and occupied destination paths. It lists copies and conversions, preserves album folders, disambiguates names that would collide after conversion, and skips the digiKam trash. It does not write files or propose deletions.

## Export a test batch

Put a few media files and their sidecars in a separate sample source directory. Use an unsynced destination to generate copies for inspection in Aves Libre.

```sh
go run . --sample-export --source /tmp/sample-source --destination /tmp/sample-output
```

Photo and video conversions use ImageMagick and FFmpeg with libx265. ExifTool embeds the selected sidecar metadata in completed outputs. The sample command refuses an overlapping source or configured archive destination, and publishes completed files without overwriting existing ones.

## Update the mobile archive

`go run . --export` uses the configured digiKam source and MobileMedia destination. Use `--dry-run` with the same paths to review the plan first. After the first export the preview also shows metadata updates, relocations, and removals.

The app keeps ownership records, its lock, and temporary renders in a hidden sibling directory such as `.MobileMedia.mobile-media`. Keep that directory with the archive. Files already present before export are treated as unrelated. Existing exports whose contents were changed outside the app block updates and removals.

The app leaves encoded media alone when only sidecar metadata changes. It finishes replacements before publishing them and removes stale owned files after successful updates. An empty or incomplete source blocks export. If at least 10 previously exported source files are missing and they account for more than 10% of the recorded archive, review the dry run and use `--allow-large-prune` with `--export` to confirm the removals.

### Import and label media during an export

Once `--export` prints `Reading file metadata`, you can import new photos or videos into digiKam and label those new items. The exporter has finished listing files, so it will pick up the additions on the next run. If it still shows `Enumerating regular files...`, wait. The exporter could discover an import before its media file or XMP sidecar is ready and stop the run.

Wait until the export finishes before moving, renaming, or deleting files already in the scan, or changing their labels if digiKam writes the changes to the media files or sidecars. Changes to those inputs can stop the export.

The exporter reads metadata from `filename.ext.xmp` sidecars. To carry over tags and star ratings, save them to the sidecars in digiKam before the next export. Pick and color labels are outside the set of fields the exporter copies from sidecars.

## Test

`go test ./...` runs the automated tests. The end-to-end fixture also uses FFmpeg and skips when the media tools are unavailable.
