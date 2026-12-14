# mobile-media

`mobile-media --stats` analyzes a collection recursively and estimates the size of a mobile archive. It reads the source files and prints a report. Progress goes to standard error.

## Run the analysis

Install Go 1.27 or later, ExifTool, and FFprobe, then run:

```sh
go run . --stats
```

The default source is `/home/christoph/Pictures`. Use `--source` to select another directory, or `--workers` to change the maximum number of concurrent inspection processes. The scan inspects regular files and skips symlinks inside the source. A large collection stored on a hard drive can take tens of minutes to scan.

The default estimate covers the entire Pictures directory, including media outside digiKam. The mobile archive draws from `/home/christoph/Pictures/digiKam` and uses `/home/christoph/Pictures/MobileMedia` as its destination. Edit the defaults and export settings in [config.go](config.go).

```sh
go run . --stats --source /path/to/collection > collection-stats.txt
```

## Read the report

Media format comes from ExifTool when it recognizes the file. A known media extension lets the scan account for a damaged or unsupported file even if ExifTool cannot identify it. FFprobe inspects video streams, including their duration, resolution, codec, and frame rate. Audio without a motion-video stream is excluded from the media totals.

Age uses embedded capture or creation dates when available and filesystem modification time otherwise. The cutoff is six calendar months before the scan started. The report shows date sources so you can gauge how many age assignments rely on modification time. The stats command works independently of digiKam.

The projection adds the measured size of recent originals to a JPEG size model for older photos and several bitrate scenarios for videos that need conversion. The report gives the assumptions and shows where original size serves as a proxy for missing metadata. GB and Mb/s are decimal units.

## Preview an export

`go run . --dry-run` previews the initial mobile archive using the digiKam source and MobileMedia destination from `config.go`. Use `--source` and `--destination` to preview a different pair.

Export modes require `sqlite3` and `findmnt` and open digiKam’s core catalog read-only. By default they use `/home/christoph/Pictures/digiKam/digikam4.db`. Use `--digikam-db /path/to/digikam4.db` for another catalog. The source must be a cataloged local collection or a folder inside one. The exporter resolves the collection through its stored volume identifier, then matches the album path and filename. Media hidden by another mounted filesystem are skipped. If the collection root is reached through a different volume, its digiKam collection UUID file must match the catalog. Volume labels must identify a single mount. The preview flags uncataloged media, missing or invalid dates, and occupied destination paths.

The exporter uses digiKam’s recorded creation date for the six-calendar-month cutoff and for the exported capture timestamp. When the date has no UTC offset, it uses the exporter’s local timezone. This approximation can shift an item near the cutoff by about a day and can shift the recorded instant for media captured in another timezone.

digiKam sidecar generation can be disabled. The exporter reads capture dates, tags and their hierarchy, star ratings, default titles and captions, and GPS from the catalog. Pick and color labels are outside the fields it exports. The preview lists copies and conversions, preserves album folders, disambiguates names that would collide after conversion, and skips the digiKam trash.

## Export a test batch

Choose a small album already cataloged in digiKam. Use an unsynced destination to generate copies for inspection in Aves Libre.

```sh
go run . --sample-export --source /home/christoph/Pictures/digiKam/Sample --destination /tmp/sample-output
```

Photo and video conversions use ImageMagick and FFmpeg with libx265. ExifTool embeds the selected catalog metadata in completed outputs. The sample command refuses an overlapping source or configured archive destination, and publishes completed files without overwriting existing ones.

## Update the mobile archive

`go run . --export` uses the configured digiKam source and MobileMedia destination. Use `--dry-run` with the same paths to review the plan first. After the first export the preview also shows metadata updates, relocations, and removals.

The app keeps ownership records, its lock, and temporary renders in a hidden sibling directory such as `.MobileMedia.mobile-media`. Keep that directory with the archive. Files already present before export are treated as unrelated. Existing exports whose contents were changed outside the app block updates and removals.

The app updates metadata without re-encoding when the source file and its copy or conversion plan stay the same. The first run after upgrading refreshes metadata in existing managed exports. It finishes replacements before publishing them and removes stale owned files after successful updates. An empty or incomplete source blocks export. If at least 10 previously exported source files are missing and they account for more than 10% of the recorded archive, review the dry run and use `--allow-large-prune` with `--export` to confirm the removals.

### Import and label media during an export

Once `--export` prints `Reading file metadata`, you can import new photos or videos into digiKam and label those new items. The exporter has finished listing files, so it will pick up the additions on the next run. If it still shows `Enumerating regular files...`, wait. The exporter could discover an import before its catalog entry is ready and stop the run.

Wait until the export finishes before moving, renaming, or deleting files already in the scan, or changing their labels if digiKam writes edits to the media files. The exporter takes one catalog snapshot after file inspection. Catalog-only edits saved after that snapshot appear on the next run.

## Test

`go test ./...` runs the automated tests. The end-to-end fixture also uses FFmpeg and skips when the media tools are unavailable.
